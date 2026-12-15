// The shared ruleset is ./eslint.config.base.mjs, synced from cplieger/ci;
// this file adds the scratch trees below.
import baseConfig from "./eslint.config.base.mjs";

// By the maintainer's ruling, web-terminal is exempt from the fleet's web UI
// rules until the web-terminal refactor, so the @cplieger/ui/eslint blocks
// the synced base adds are dropped here.
const base = baseConfig.filter((c) => c.name !== "cplieger/ui-recommended");

export default [
  ...base,
  {
    // Stryker's sandbox and report output and other scratch trees. All are
    // gitignored, but ESLint flat config does not read .gitignore, so a leftover
    // scratch tree makes `npm run lint:eslint` fail on hundreds of copied,
    // @ts-nocheck-stamped files. .prettierignore and vitest.config.ts
    // exclude the same trees. App-local by design: these are this repo's scratch
    // names and do not belong in the shared canonical config.
    ignores: ["**/.stryker-tmp/**", "**/reports/**", "**/.code-review/**"],
  },
];
