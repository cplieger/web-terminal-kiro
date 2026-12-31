// Builds the page and the program with it once for all tests. WEB_TERMINAL names one that is
// built already.
import { execFileSync } from "node:child_process";
import { cpSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const page = join(import.meta.dirname, "..");
const root = join(page, "..");

export default function build(): (() => void) | undefined {
  if (process.env["WEB_TERMINAL"] !== undefined) {
    return undefined;
  }
  const run = (cwd: string, program: string, ...args: string[]): void => {
    execFileSync(program, args, { cwd, stdio: ["ignore", "ignore", "inherit"] });
  };
  run(page, "node", "node_modules/vite/bin/vite.js", "build");
  const dist = join(root, "dist");
  rmSync(dist, { recursive: true, force: true });
  cpSync(join(page, "dist"), dist, { recursive: true });
  const folder = mkdtempSync(join(tmpdir(), "web-terminal-kiro-"));
  process.env["WEB_TERMINAL"] = join(folder, "web-terminal-kiro");
  // The folder for pictures is one of the image, which nobody may write to here.
  const pictures = `github.com/cplieger/web-terminal-kiro/internal/app.pictures=${join(folder, "pictures")}`;
  run(root, "go", "build", "-ldflags", `-X ${pictures}`, "-o", process.env["WEB_TERMINAL"], ".");
  return () => {
    rmSync(folder, { recursive: true, force: true });
  };
}
