// Two projects; the default is the browser (real headless Chromium), and a
// `.node.test.ts` file opts out. app.node.test.ts is the only one: it walks
// dependency src trees, lists the served directory and reads PNG bytes, which no
// Vite import can express. The browser half reads assets as `?raw` imports, so a
// renamed asset fails to resolve. The glob has no src/ prefix because the tests
// sit at the package root: check the per-project file counts after touching it.
import { playwright } from "@vitest/browser-playwright";
import { configDefaults, defineConfig } from "vitest/config";

// configDefaults.exclude keeps vitest's "**/node_modules/**"; a leftover Stryker
// sandbox would double-collect mutated copies; "*.e2e.test.ts" files are
// Playwright specs, which fail at collection under vitest.
const EXCLUDED = [...configDefaults.exclude, "**/.stryker-tmp/**", "**/*.e2e.test.ts"];

// The one file that cannot run in the browser. Spelled once and used twice: the
// node project's include and the browser project's exclude must never disagree,
// or a test runs in both projects or in neither.
const NODE_TESTS = "**/*.node.test.ts";

export default defineConfig({
  test: {
    projects: [
      {
        // Without extends a project inherits none of the root options below.
        extends: true,
        test: {
          name: "node",
          environment: "node",
          include: [NODE_TESTS],
        },
      },
      {
        extends: true,
        // The `?raw` imports in app.test.ts read ../static, which sits OUTSIDE
        // this package (the Vite root). Browser Mode serves every module over
        // HTTP, and Vite refuses to serve a path outside the workspace root it
        // infers, so without this the served-markup imports 403 and the whole
        // browser suite fails to import. Spelled as the two directories that are
        // actually read, because setting this option replaces Vite's default
        // rather than adding to it.
        server: { fs: { allow: [".", "../static"] } },
        // app.test.ts imports app.ts through a computed, @vite-ignore dynamic import,
        // which Vite's startup scan cannot follow, so app.ts is a scan entry. A package
        // found only later is optimized mid-run and reloads the test with its mocks unbound.
        optimizeDeps: { entries: ["app.ts"] },
        test: {
          name: "browser",
          // Test files co-located with source, named *.test.ts
          include: ["**/*.test.ts"],
          exclude: [...EXCLUDED, NODE_TESTS],
          browser: {
            enabled: true,
            headless: true,
            provider: playwright({
              launchOptions: {
                channel: "chromium",
                // Chromium delivers animation frames at ~60Hz, so each frame a test awaits
                // costs it ~16.7ms; this removes the cap.
                args: ["--disable-frame-rate-limit"],
              },
            }),
            instances: [{ browser: "chromium" }],
            // Fixed viewport so anything layout-dependent is reproducible; a
            // real browser computes real boxes.
            viewport: { width: 1280, height: 720 },
            // A failure screenshot per failing test is noise in CI and cannot be
            // read from a job log; the assertion diff is the useful artifact.
            screenshotFailures: false,
          },
        },
      },
    ],

    exclude: EXCLUDED,

    // Forbid .only tests unconditionally — not just in CI.
    allowOnly: false,

    // app.test.ts and app.node.test.ts cover web-terminal-kiro's thin bootstrap
    // (the createTerminal() wiring); the terminal
    // logic itself is tested in @cplieger/web-terminal-ui and @cplieger/web-terminal-engine.
    // Deleting, misnaming, or excluding that suite must fail rather than
    // report green with zero tests.
    passWithNoTests: false,

    // Require explicit imports of describe/it/expect from "vitest".
    globals: false,

    // Force every test to call at least one expect(). Catches tests that
    // accidentally pass because they never assert anything.
    expect: {
      requireAssertions: true,
    },

    // Reset/restore all mocks and stubs before each test. mockReset clears call
    // history first, so no separate clearMocks is needed.
    mockReset: true,
    restoreMocks: true,
    unstubEnvs: true,
    unstubGlobals: true,

    // Stop after the first failure in CI; collect full results locally.
    bail: process.env["CI"] ? 1 : 0,

    // Per-test timeout. These small unit tests should never need more than 2s.
    testTimeout: 2000,
    hookTimeout: 5000,

    // The node half's cost is synchronous fixture reads plus the importmap walk
    // over both dependency src trees (85-140 ms, left visible on purpose). The
    // option is root-only, so browser round trips exceed it: an annotation, never
    // a failure.
    slowTestThreshold: 100,

    // Reproducible ordering. hooks: "stack" = afterEach/afterAll run in
    // reverse definition order (correct teardown semantics).
    sequence: {
      shuffle: { files: false, tests: false },
      concurrent: false,
      hooks: "stack",
    },

    // Print stack traces with every console.* call in tests.
    printConsoleTrace: true,

    // V8 coverage with AST-accurate remapping. Root-level: coverage is merged
    // across both projects, so the thresholds below are the whole suite's.
    coverage: {
      provider: "v8",
      include: ["**/*.ts"],
      // vitest ships no coverage exclusions, so this is the whole set. The "**/"
      // prefixes are needed on vitest 5, which matches root-relative paths without
      // `contains`; "node_modules/**" keeps untested-file discovery out of the
      // dependency tree; "*.config.ts" and "*.d.ts" files would otherwise report
      // at 0% and hold the thresholds red.
      exclude: ["node_modules/**", "**/*.test.ts", "**/*.d.ts", "**/*.config.ts"],
      reportOnFailure: true,
      reporter: ["text", "text-summary", "lcov"],
      thresholds: {
        // Two modules: the bootstrap (app.ts, 100% on all axes) and image-paste.ts,
        // whose sliver is the no-OffscreenCanvas fallback and the 256 MiB
        // pre-flight, neither reachable in Chromium without a huge allocation.
        lines: 90,
        functions: 90,
        branches: 90,
        statements: 90,
      },
    },

    chaiConfig: {
      truncateThreshold: 0,
      showDiff: true,
      includeStack: true,
    },
  },
});
