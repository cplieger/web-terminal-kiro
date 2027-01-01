// A server of its own for a test file, with a person who has an authenticator app, and the
// browsers that open it.
import { execFileSync, spawn } from "node:child_process";
import { createHmac } from "node:crypto";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

import {
  chromium,
  firefox,
  webkit,
  request,
  type APIRequestContext,
  type Browser,
  type BrowserContext,
  type Page,
} from "playwright";
import { expect } from "vitest";

const ENGINES = { chromium, firefox, webkit };
export type Engine = keyof typeof ENGINES;
const isEngine = (name: string): name is Engine => Object.hasOwn(ENGINES, name);

/** The browsers of this run. */
export const engines: readonly Engine[] = (
  process.env["CPLIEGER_BROWSERS"] ?? "chromium,firefox,webkit"
)
  .split(",")
  .filter(isEngine);

export const USERNAME = "owner@example.org";
export const PASSWORD = "a long and good password";

const freePort = async (): Promise<number> =>
  await new Promise((resolve, reject) => {
    const probe = createServer();
    probe.on("error", reject);
    probe.listen(0, "127.0.0.1", () => {
      const at = probe.address();
      probe.close(() => {
        resolve(typeof at === "object" && at !== null ? at.port : 0);
      });
    });
  });

/** The code that an authenticator app shows for `key` now. */
export function codeOf(key: string): string {
  const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  const bits = Array.from(key.replaceAll(" ", ""), (letter) =>
    letters.indexOf(letter).toString(2).padStart(5, "0"),
  ).join("");
  const secret = Buffer.from((bits.match(/.{8}/gu) ?? []).map((byte) => Number.parseInt(byte, 2)));
  const step = Buffer.alloc(8);
  step.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30_000)));
  const mac = createHmac("sha1", secret).update(step).digest();
  const at = (mac.at(-1) ?? 0) & 15;
  return String((mac.readUInt32BE(at) & 0x7f_ff_ff_ff) % 1_000_000).padStart(6, "0");
}

/** Ends when the app shows its next code, since a server takes each code once. */
export const nextCode = async (): Promise<void> => {
  await new Promise((over) => setTimeout(over, 30_000 - (Date.now() % 30_000) + 200));
};

/** A kiro-cli that is signed in and says how it was started. Then it runs what $HOME/says holds,
 *  such as a report, and is a shell. */
const KIRO = `#!/bin/bash
case $1 in
whoami) exit 0 ;;
chat)
  shift
  echo "with[$*]"
  [ ! -f "$HOME/says" ] || . "$HOME/says"
  exec bash --norc
  ;;
esac
exit 1
`;

export interface Server {
  readonly url: string;
  /** The home folder that kiro-cli gets. */
  readonly home: string;
  /** Ends the server and starts it again over the same data. */
  readonly restart: () => Promise<void>;
  /** Runs `web-terminal-kiro admin`. */
  readonly admin: (...args: readonly string[]) => string;
  readonly stop: () => Promise<void>;
}

export async function startServer(): Promise<Server> {
  const program = process.env["WEB_TERMINAL"] ?? "";
  const folder = mkdtempSync(join(tmpdir(), "web-terminal-kiro-"));
  const [product, plain, ops] = [await freePort(), await freePort(), await freePort()];
  const home = join(folder, "home");
  for (const name of ["run", "data", "home", "bin"]) {
    mkdirSync(join(folder, name), { mode: 0o700 });
  }
  writeFileSync(join(folder, "bin", "kiro-cli"), KIRO, { mode: 0o755 });
  const env = {
    ...process.env,
    DATA_DIR: join(folder, "data"),
    KEY_PATH: "",
    ADMIN_SOCKET: join(folder, "run", "admin.sock"),
    LISTEN_ADDR: `127.0.0.1:${String(product)}`,
    PLAIN_LISTEN_ADDR: `127.0.0.1:${String(plain)}`,
    OPS_LISTEN_ADDR: `127.0.0.1:${String(ops)}`,
    HOME: home,
    PATH: `${join(folder, "bin")}:${process.env["PATH"] ?? ""}`,
    // Nothing is installed: kiro-cli is the one on PATH, and there are no tools.
    KIRO_CLI_VERSION: "",
    KIRO_CLI_TOOLS_DIR: "",
  };
  const start = async (): Promise<() => Promise<void>> => {
    const app = spawn(program, { env, stdio: ["ignore", "ignore", "pipe"] });
    let log = "";
    const ended = new Promise<void>((over) => {
      app.on("exit", () => {
        over();
      });
    });
    await new Promise<void>((resolve, reject) => {
      app.stderr.on("data", (text: Buffer) => {
        log += text.toString();
        if (log.includes("app.service.ready")) {
          resolve();
        }
      });
      app.on("exit", () => {
        reject(new Error(`the server ended: ${log}`));
      });
    });
    return async () => {
      app.kill("SIGTERM");
      await ended;
    };
  };
  let end = await start();
  return {
    url: `https://127.0.0.1:${String(product)}`,
    home,
    admin: (...args) =>
      execFileSync(program, ["admin", ...args], { env, stdio: ["ignore", "pipe", "ignore"] })
        .toString()
        .trim(),
    restart: async () => {
      await end();
      end = await start();
    },
    stop: async () => {
      await end();
      rmSync(folder, { recursive: true, force: true });
    },
  };
}

/** The person whose server it is, set up without a browser. */
export interface Owner {
  /** Their authenticator app. */
  readonly key: string;
  /** Calls below /api as a page of theirs. */
  readonly call: (
    method: string,
    path: string,
    body?: object,
    headers?: Readonly<Record<string, string>>,
  ) => Promise<unknown>;
  /** A window of `browser` in which they are signed in. */
  readonly window: (browser: Browser) => Promise<BrowserContext>;
}

export async function setUp(server: Server): Promise<Owner> {
  const api: APIRequestContext = await request.newContext({
    baseURL: server.url,
    ignoreHTTPSErrors: true,
    extraHTTPHeaders: { Origin: server.url, "Sec-Fetch-Site": "same-origin" },
  });
  let account = "";
  const call = async (
    method: string,
    path: string,
    body?: object,
    more: Readonly<Record<string, string>> = {},
  ): Promise<unknown> => {
    const headers = { ...more, ...(account !== "" && { "Account-Expect": account }) };
    const answer = await api.fetch(`/api${path}`, {
      method,
      headers,
      ...(body !== undefined && { data: body }),
    });
    account = answer.headers()["account-hint"] ?? account;
    const text = await answer.text();
    expect(answer.ok(), [method, path, "answers", answer.status(), text].join(" ")).toBe(true);
    return text === "" ? undefined : JSON.parse(text);
  };
  const token = server.admin("setup-token");
  const { pending } = (await call("POST", "/auth/setup/password", {
    token,
    username: USERNAME,
    password: PASSWORD,
  })) as { pending: { ticket: string } };
  const { ticket } = pending;
  const { text: key } = (await call("POST", "/auth/pending/totp/begin", { ticket })) as {
    text: string;
  };
  await call("POST", "/auth/pending/totp/finish", { ticket, code: codeOf(key) });
  await call("GET", "/auth/me");
  return {
    key,
    call,
    window: async (browser) =>
      await openWindow(browser, { storageState: await api.storageState() }),
  };
}

type WindowOptions = NonNullable<Parameters<Browser["newContext"]>[0]>;

export const openWindow = async (
  browser: Browser,
  options: WindowOptions = {},
): Promise<BrowserContext> =>
  await browser.newContext({
    ignoreHTTPSErrors: true,
    viewport: { width: 1000, height: 700 },
    ...options,
  });

export const openBrowser = async (engine: Engine): Promise<Browser> =>
  await ENGINES[engine].launch();

/** What went wrong in `page`: errors of its scripts, and what its policy refused. */
export function faultsOf(page: Page): string[] {
  const faults: string[] = [];
  page.on("pageerror", (error) => faults.push(error.message));
  page.on("console", (message) => {
    // What the server refuses is no fault of the page, nor is that it is away for a moment, and
    // WebKit names a word for Android.
    const isExpected =
      /^Failed to load resource|interactive-widget|WebSocket connection to|establish a connection|Could not connect|connection was (?:refused|interrupted)|NetworkError/iu.test(
        message.text(),
      );
    if (message.type() === "error" && !isExpected) {
      faults.push(message.text());
    }
  });
  return faults;
}

/** Changes a section of the settings. */
export async function set(owner: Owner, section: string, change: object): Promise<void> {
  const { tag, value } = (await owner.call("GET", `/settings/${section}`)) as {
    tag: string;
    value: object;
  };
  const body = { value: { ...value, ...change } };
  await owner.call("PUT", `/settings/${section}`, body, { "If-Match": `"${tag}"` });
}
