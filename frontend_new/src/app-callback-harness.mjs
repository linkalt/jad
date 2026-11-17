// Executable harness for App's actual run-release callbacks (T-027 Step 17).
//
// It compiles the current `App.tsx` with the existing Vite/Oxc toolchain (`transformWithOxc`, `parseAst`) and
// locates, structurally and uniquely, the unchanged source of:
// - the `.then`/`.catch`/`.finally` callbacks of the one stream chain in `submitMessage` and in `attachToRun`,
//   together with that chain's own `isOwnedStreamCallback`;
// - the callback passed to `useCallback` for `detachRun`.
// Each is evaluated over a caller-supplied scope that binds every free identifier the code reads (App state
// setters, refs and imported helpers). A free identifier the scope does not bind fails loudly, so a changed
// App body is never silently run against a stale harness. Nothing is copied, rewritten or removed.
// This executes App's callback bodies; it is not a mounted React or browser test.

import {readFileSync} from 'node:fs';

const APP_URL = new URL('./App.tsx', import.meta.url);

function walk(node, visit, parent, key) {
  if (node === null || typeof node !== 'object' || typeof node.type !== 'string') {
    return;
  }
  visit(node, parent, key);
  for (const childKey of Object.keys(node)) {
    const value = node[childKey];
    if (Array.isArray(value)) {
      for (const child of value) {
        walk(child, visit, node, childKey);
      }
    } else if (value !== null && typeof value === 'object') {
      walk(value, visit, node, childKey);
    }
  }
}

function single(found, what) {
  if (found.length !== 1) {
    throw new Error(`App.tsx: expected exactly one ${what}, found ${found.length}`);
  }
  return found[0];
}

function declaredNames(pattern, into) {
  if (pattern === null || pattern === undefined) {
    return;
  }
  switch (pattern.type) {
    case 'Identifier':
      into.add(pattern.name);
      break;
    case 'ObjectPattern':
      for (const property of pattern.properties) {
        declaredNames(property.type === 'RestElement' ? property.argument : property.value, into);
      }
      break;
    case 'ArrayPattern':
      for (const element of pattern.elements) {
        declaredNames(element, into);
      }
      break;
    case 'AssignmentPattern':
      declaredNames(pattern.left, into);
      break;
    case 'RestElement':
      declaredNames(pattern.argument, into);
      break;
  }
}

/** Identifiers a function reads from its enclosing scopes (globals excluded). */
function freeIdentifiers(fn) {
  const declared = new Set();
  const referenced = new Set();
  walk(fn, (node, parent, key) => {
    if (node.type === 'VariableDeclarator') {
      declaredNames(node.id, declared);
    } else if (node.type.includes('Function')) {
      for (const param of node.params) {
        declaredNames(param, declared);
      }
      if (node.id) {
        declared.add(node.id.name);
      }
    } else if (node.type === 'CatchClause') {
      declaredNames(node.param, declared);
    } else if (node.type === 'Identifier') {
      if (parent?.type === 'MemberExpression' && key === 'property' && !parent.computed) {
        return;
      }
      if (parent?.type === 'Property' && key === 'key' && !parent.computed) {
        return;
      }
      referenced.add(node.name);
    }
  });
  return [...referenced].filter(
    name => !declared.has(name) && name !== 'undefined' && !(name in globalThis),
  );
}

function useCallbackBody(ast, name) {
  const found = [];
  walk(ast, node => {
    if (
      node.type === 'VariableDeclarator' &&
      node.id.type === 'Identifier' &&
      node.id.name === name &&
      node.init?.type === 'CallExpression' &&
      node.init.callee.type === 'Identifier' &&
      node.init.callee.name === 'useCallback'
    ) {
      found.push(node.init.arguments[0]);
    }
  });
  return single(found, `useCallback declaration of ${name}`);
}

/** The settlement callbacks of the one `<streamCall>(...).then(..).catch(..).finally(..)` chain in `owner`. */
function streamChain(owner, ownerName, streamCall) {
  const chains = [];
  walk(owner, node => {
    if (
      node.type === 'CallExpression' &&
      node.callee.type === 'MemberExpression' &&
      !node.callee.computed &&
      node.callee.property.name === 'finally'
    ) {
      const catchCall = node.callee.object;
      const thenCall = catchCall?.callee?.object;
      const started = thenCall?.callee?.object;
      if (
        catchCall?.type === 'CallExpression' &&
        catchCall.callee.property?.name === 'catch' &&
        thenCall?.type === 'CallExpression' &&
        thenCall.callee.property?.name === 'then' &&
        started?.type === 'CallExpression' &&
        started.callee.type === 'Identifier' &&
        started.callee.name === streamCall
      ) {
        chains.push({then: thenCall.arguments[0], catch: catchCall.arguments[0], finally: node.arguments[0]});
      }
    }
  });
  const chain = single(chains, `${streamCall}(...).then().catch().finally() chain in ${ownerName}`);
  const owned = [];
  walk(owner, node => {
    if (node.type === 'VariableDeclarator' && node.id.type === 'Identifier' && node.id.name === 'isOwnedStreamCallback') {
      owned.push(node.init);
    }
  });
  return {...chain, isOwnedStreamCallback: single(owned, `isOwnedStreamCallback in ${ownerName}`)};
}

/**
 * Builds a factory evaluating `functions` (name -> AST node) in one shared closure whose free identifiers
 * are bound, as mutable `let`s, from the scope object; returns `scope => ({name: function})`.
 */
function closureFactory(code, functions, label) {
  const names = new Set();
  for (const node of Object.values(functions)) {
    for (const name of freeIdentifiers(node)) {
      names.add(name);
    }
  }
  const free = [...names].filter(name => !Object.hasOwn(functions, name)).sort();
  const body = [
    `const missing = ${JSON.stringify(free)}.filter(name => !Object.hasOwn(scope, name));`,
    `if (missing.length > 0) throw new Error(${JSON.stringify(label)} + ': scope does not bind ' + missing.join(', '));`,
    free.length > 0 ? `let {${free.join(', ')}} = scope;` : '',
    ...Object.entries(functions).map(([name, node]) => `const ${name} = (${code.slice(node.start, node.end)});`),
    `return {${Object.keys(functions).join(', ')}};`,
  ].join('\n');
  const make = new Function('scope', body);
  return Object.assign(scope => make(scope), {freeIdentifiers: free});
}

/** Loads the current App.tsx callbacks. */
export async function loadAppRunCallbacks() {
  const {transformWithOxc, parseAst} = await import('vite');
  const source = readFileSync(APP_URL, 'utf8');
  const {code} = await transformWithOxc(source, 'App.tsx', {jsx: {runtime: 'automatic'}});
  const ast = parseAst(code);
  const submit = streamChain(useCallbackBody(ast, 'submitMessage'), 'submitMessage', 'streamSessionRun');
  const attach = streamChain(useCallbackBody(ast, 'attachToRun'), 'attachToRun', 'attachSessionRun');
  const detach = useCallbackBody(ast, 'detachRun');
  const settlement = ({isOwnedStreamCallback, then, catch: onCatch, finally: onFinally}, label) =>
    closureFactory(code, {isOwnedStreamCallback, onThen: then, onCatch, onFinally}, label);
  return {
    /** `scope => {isOwnedStreamCallback, onThen, onCatch, onFinally}` for one stream of `submitMessage`. */
    submitChain: settlement(submit, 'submitMessage stream chain'),
    /** The same for `attachToRun`. */
    attachChain: settlement(attach, 'attachToRun stream chain'),
    /** `scope => {detachRun}`. */
    detachRun: closureFactory(code, {detachRun: detach}, 'detachRun'),
  };
}
