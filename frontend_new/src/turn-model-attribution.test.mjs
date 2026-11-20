import assert from 'node:assert/strict';
import {test} from 'node:test';

const {resolveAssistantTurnModels, resolveLiveAssistantModel, userTurnModelAttribution} =
  await import('./turn-model-attribution.ts');

const primary = (provider, model, effort) => ({
  version: 1, scope: 'prepared_primary', provider, model,
  ...(effort === undefined ? {} : {reasoning: {effort}}),
});
const user = (id, turnId, settings, kind) => ({
  id, sender: 'user', ...(settings === undefined ? {} : {settings}),
  ui: {...(turnId === undefined ? {} : {turnId}), ...(kind === undefined ? {} : {kind})},
});
const assistant = (id, turnId) => ({id, sender: 'assistant', ...(turnId === undefined ? {} : {ui: {turnId}})});

test('a user row yields only a complete prepared_primary pair', () => {
  assert.deepEqual(userTurnModelAttribution(user('u', 't', primary('p', 'm', 'high'))), {provider: 'p', model: 'm', effort: 'high'});
  assert.deepEqual(userTurnModelAttribution(user('u', 't', primary('p', 'm'))), {provider: 'p', model: 'm'});
  assert.equal(userTurnModelAttribution(user('u', 't', {version: 1, scope: 'requested', reasoning: {effort: 'high'}})), undefined);
  assert.equal(userTurnModelAttribution(user('u', 't', primary('p', undefined))), undefined);
  assert.equal(userTurnModelAttribution(user('u', 't', primary('http://evil', 'm'))), undefined);
  assert.equal(userTurnModelAttribution(user('u', 't')), undefined);
  assert.equal(userTurnModelAttribution({...assistant('a', 't'), settings: primary('p', 'm')}), undefined);
});

test('each assistant row gets its own turn\'s model; turns never leak into each other', () => {
  const map = resolveAssistantTurnModels([
    user('u1', 't1', primary('p1', 'm1', 'low')), assistant('a1', 't1'),
    user('u2', 't2', primary('p2', 'm2')), assistant('a2', 't2'), assistant('a2b', 't2'),
    user('u3', 't3'), assistant('a3', 't3'),
  ]);
  assert.deepEqual(map.get('a1'), {provider: 'p1', model: 'm1', effort: 'low'});
  assert.deepEqual(map.get('a2'), {provider: 'p2', model: 'm2'});
  assert.deepEqual(map.get('a2b'), {provider: 'p2', model: 'm2'});
  assert.equal(map.has('a3'), false);
});

test('a steer row after the initiating row does not change the turn\'s model', () => {
  const map = resolveAssistantTurnModels([
    user('u1', 't1', primary('p1', 'm1')), user('s1', 't1', primary('px', 'mx'), 'steer'), assistant('a1', 't1'),
  ]);
  assert.deepEqual(map.get('a1'), {provider: 'p1', model: 'm1'});
});

test('an unkeyed initiating row matches by position and does not leak across turns', () => {
  const map = resolveAssistantTurnModels([
    user('u1', undefined, primary('p1', 'm1')), assistant('a1', 't1'), assistant('a1b', 't1'),
    assistant('a-other', 't9'),
    user('u2', 't2', primary('p2', 'm2')), assistant('a2', 't2'),
    user('u3', undefined), assistant('a3', 't3'),
  ]);
  assert.deepEqual(map.get('a1'), {provider: 'p1', model: 'm1'});
  assert.deepEqual(map.get('a1b'), {provider: 'p1', model: 'm1'});
  assert.equal(map.has('a-other'), false);
  assert.deepEqual(map.get('a2'), {provider: 'p2', model: 'm2'});
  assert.equal(map.has('a3'), false);
});

test('a keyed initiating row never lends its model to an assistant row of another or no turn', () => {
  const map = resolveAssistantTurnModels([user('u1', 't1', primary('p1', 'm1')), assistant('a-x', 't2'), assistant('a-none')]);
  assert.equal(map.has('a-x'), false);
  assert.equal(map.has('a-none'), false);
});

test('the live model is matched by turn ID only', () => {
  const rows = [user('u1', 't1', primary('p1', 'm1', 'high')), user('u2', 't2')];
  assert.deepEqual(resolveLiveAssistantModel(rows, 't1'), {provider: 'p1', model: 'm1', effort: 'high'});
  assert.equal(resolveLiveAssistantModel(rows, 't2'), undefined);
  assert.equal(resolveLiveAssistantModel(rows, 't9'), undefined);
  assert.equal(resolveLiveAssistantModel(rows, undefined), undefined);
  assert.equal(resolveLiveAssistantModel(rows, ''), undefined);
});
