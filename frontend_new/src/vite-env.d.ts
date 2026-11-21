/// <reference types="vite/client" />

declare module 'virtual:catalog-schemes' {
  /** Every .json file under sample/schemes, at any depth, parsed, keyed by POSIX path relative to it (e.g. "profiles/profile.schema.json"). */
  const schemes: Record<string, unknown>;
  export default schemes;
}
