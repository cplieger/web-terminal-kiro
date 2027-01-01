// What only this app has in the browser: Kiro in each tab, its pictures, and tabs that go on
// after a restart. What every terminal does is tested where that is made.
import { readFileSync, rmSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";

import type { Browser, BrowserContext, Page } from "playwright";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it } from "vitest";

import {
  engines,
  faultsOf,
  openBrowser,
  set,
  setUp,
  startServer,
  type Owner,
  type Server,
} from "./server.ts";

const CONVERSATION = "sess_47400f57-1c2d-4e5f-8a9b-00000000000a";

/** A script by which kiro-cli says which conversation it holds (OSC 7577). */
const reports = (...argv: readonly string[]): string => {
  const words = argv.map((word) => Buffer.from(word).toString("base64")).join(",");
  return `body="pid=$$:time=$(date +%s):argv=${words}"
mac=$(printf '%s:%s' "$body" "$OSC7577_TOKEN" | sha256sum | cut -c1-64)
printf '\\033]7577;%s:mac=%s\\033\\\\' "$body" "$mac"
`;
};

const shown = (page: Page): Promise<string> => page.locator("main").innerText();

/** Waits for `text` in the terminal on the screen. A line that is full goes on in the next. */
async function shows(page: Page, text: string): Promise<void> {
  await expect
    .poll(async () => (await shown(page)).replaceAll("\n", ""), { timeout: 20_000 })
    .toContain(text);
}

describe.each(engines)("%s", (engine) => {
  let browser: Browser;
  let server: Server;
  let owner: Owner;
  let context: BrowserContext;
  let page: Page;
  let faults: string[];

  beforeAll(async () => {
    browser = await openBrowser(engine);
  });
  afterAll(async () => {
    await browser.close();
  });
  beforeEach(async () => {
    server = await startServer();
    owner = await setUp(server);
    context = await owner.window(browser);
    page = await context.newPage();
    faults = faultsOf(page);
  });
  afterEach(async () => {
    expect(faults).toEqual([]);
    await context.close();
    await server.stop();
  });

  it("starts Kiro in the first tab, and in the next by the settings", async () => {
    await page.goto(server.url);
    await shows(page, "with[]");
    await set(owner, "kiro", { flags: "--effort high" });
    await page.locator(".wt-tab-new").click();
    await shows(page, "with[--effort high]");
    expect(await page.title()).toContain("Web Terminal for Kiro");
  });

  it("puts a pasted picture on the server and types its path", async () => {
    // The image has /uploads, and a test may not write there: build.ts links another folder in.
    await page.addInitScript(() => {
      const { fetch } = globalThis;
      globalThis.fetch = async (...args) => {
        const answer = await fetch(...args);
        if (!answer.ok || !answer.url.endsWith("/api/pictures/add")) {
          return answer;
        }
        const { path } = (await answer.json()) as { path: string };
        document.documentElement.dataset["stored"] = path;
        const { status, headers } = answer;
        const name = path.slice(path.lastIndexOf("/") + 1);
        return new Response(JSON.stringify({ path: `/uploads/${name}` }), { status, headers });
      };
    });
    await page.goto(server.url);
    await shows(page, "with[]");
    await page.evaluate(async () => {
      const canvas = new OffscreenCanvas(8, 8);
      canvas.getContext("2d")?.fillRect(0, 0, 8, 8);
      const picture = await canvas.convertToBlob({ type: "image/png" });
      const data = new DataTransfer();
      data.items.add(new File([picture], "image.png", { type: "image/png" }));
      const paste = new ClipboardEvent("paste", { bubbles: true, cancelable: true });
      // Firefox leaves the data out of an event that a script makes.
      Object.defineProperty(paste, "clipboardData", { value: data });
      document.querySelector(".term-input")?.dispatchEvent(paste);
    });
    await shows(page, "/uploads/pasted-");
    const stored = (await page.locator("html").getAttribute("data-stored")) ?? "";
    await shows(page, basename(stored));
    expect(readFileSync(stored).subarray(1, 4).toString()).toBe("PNG");
  });

  it("marks the icon of the browser tab while a Kiro in the background waits for a person", async () => {
    await page.goto(server.url);
    await shows(page, "with[]");
    const icon = (): Promise<string | null> =>
      page.locator('link[rel="icon"]').first().getAttribute("href");
    const own = await icon();
    await page.keyboard.type("sleep 1; printf '\\033]7501;state=blocked\\033\\\\'\n");
    await page.locator(".wt-tab-new").click();
    await expect.poll(icon, { timeout: 20_000 }).toMatch(/^data:image\/svg.*circle/u);
    expect(await page.title()).toMatch(/^\(1\) /u);
    await page.locator(".wt-tab").first().click();
    await expect.poll(icon, { timeout: 20_000 }).toBe(own);
  });

  it("goes on with the conversation after the server has started again", async () => {
    const says = join(server.home, "says");
    writeFileSync(
      says,
      reports("kiro-cli", "chat", "--agent-engine=v3", "--cloud", "--resume-id", CONVERSATION),
    );
    await page.goto(server.url);
    await shows(page, "with[]");
    await expect.poll(() => page.url(), { timeout: 20_000 }).toContain(CONVERSATION);
    rmSync(says);
    await server.restart();
    await shows(page, `with[--agent-engine=v3 --cloud --resume-id ${CONVERSATION}]`);
    expect(page.url()).toContain(CONVERSATION);
  });
});
