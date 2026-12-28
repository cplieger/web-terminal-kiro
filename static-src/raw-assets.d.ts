// Types for Vite's `?raw` import suffix, which app.test.ts uses to read served
// assets as text. Declared here, not through "vite/client" in tsconfig.test.json,
// because vite is only a transitive dependency; only `?raw` is declared, so a
// mistyped `?url` import fails to compile.
declare module "*?raw" {
  const content: string;
  export default content;
}
