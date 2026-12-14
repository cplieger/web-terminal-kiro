import { expect, test, type Page } from "@playwright/test";

// The terminal raises toasts and announcements only through the callbacks app.ts
// passes to createTerminal, so these fail when that wiring, @cplieger/ui's modules,
// its stylesheet, the assets it loads or the CSP that admits them goes missing.
// Needs a session that prints a line: any kiro-cli on PATH whose chat writes output.

// A live region is emptied and rewritten for every message, so only a record of
// each write shows what was said. Installed before the page's own scripts.
function recordFeedback(): void {
  const said: string[] = [];
  const csp: string[] = [];
  addEventListener("securitypolicyviolation", (e) => {
    csp.push(`${e.violatedDirective} ${e.blockedURI}`);
  });
  const note = (n: Node): void => {
    const el = n instanceof Element ? n : n.parentElement;
    const text = el?.closest('[aria-live]:not([aria-live="off"])')?.textContent?.trim() ?? "";
    if (text !== "") {
      said.push(text);
    }
  };
  new MutationObserver((records) => {
    for (const r of records) {
      note(r.target);
      r.addedNodes.forEach(note);
    }
  }).observe(document, { subtree: true, childList: true, characterData: true });
  Object.assign(window, { __said: said, __csp: csp });
}

const said = (page: Page): Promise<string[]> =>
  page.evaluate(() => (window as unknown as { __said: string[] }).__said);

// The toasts showing in ui's open popover stack, with the layout only its
// stylesheet gives them: the UA style would draw a centred block box.
const shownToasts = (page: Page) =>
  page.evaluate(() =>
    [...document.querySelectorAll(".cp-toaster:popover-open .cp-toast")].map((t) => {
      const r = t.getBoundingClientRect();
      return {
        title: t.querySelector(".cp-toast-text strong")?.textContent ?? "",
        display: getComputedStyle(t).display,
        right: Math.round(innerWidth - r.right),
        bottom: Math.round(innerHeight - r.bottom),
      };
    }),
  );

let problems: string[];

test.beforeEach(async ({ page }) => {
  problems = [];
  page.on("console", (msg) => {
    // The browser logs the mocked upload refusal, which one test asks for.
    if (msg.type() === "error" && !msg.location().url.includes("/api/uploads")) {
      problems.push(`console: ${msg.text()}`);
    }
  });
  page.on("pageerror", (err) => problems.push(`exception: ${err.message}`));
  page.on("response", (res) => {
    if (res.status() >= 400 && !res.url().includes("/api/uploads")) {
      problems.push(`${String(res.status())} ${res.url()}`);
    }
  });
  await page.context().grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.addInitScript(recordFeedback);
  await page.goto("/", { waitUntil: "load" });
  await expect(page.locator(".term-input").first()).toBeAttached({ timeout: 15_000 });
});

test.afterEach(async ({ page }) => {
  const csp = await page.evaluate(() => (window as unknown as { __csp: string[] }).__csp);
  expect(csp, "CSP violations").toEqual([]);
  expect(problems, "console errors, exceptions and failed loads").toEqual([]);
});

test("a refused image paste shows ui's toast and says it", async ({ page }) => {
  await page.route("**/api/uploads", (route) =>
    route.fulfill({ status: 413, json: { code: "upload_too_large" } }),
  );
  await page.evaluate(async () => {
    const canvas = new OffscreenCanvas(16, 16);
    canvas.getContext("2d")?.fillRect(0, 0, 16, 16);
    const png = await canvas.convertToBlob({ type: "image/png" });
    await navigator.clipboard.write([new ClipboardItem({ "image/png": png })]);
  });
  await page.locator(".term-input").first().focus();

  await page.keyboard.press("Control+V");

  await expect
    .poll(() => shownToasts(page), { timeout: 10_000 })
    .toContainEqual(expect.objectContaining({ title: "Image too large to paste" }));
  const toast = (await shownToasts(page)).find((t) => t.title === "Image too large to paste");
  expect(toast?.display).toBe("grid");
  expect(toast?.right).toBeGreaterThanOrEqual(0);
  expect(toast?.right).toBeLessThan(64);
  expect(toast?.bottom).toBeGreaterThanOrEqual(0);
  expect(toast?.bottom).toBeLessThan(160);
  await expect.poll(() => said(page)).toContain("Image too large to paste");
});

test("copying a terminal selection shows the Copied toast", async ({ page }) => {
  const row = page.locator(".term-output > :not(.term-trim-marker)", { hasText: /\S/ }).first();
  await expect(row).toBeAttached({ timeout: 15_000 });
  await row.evaluate((el) => {
    const range = document.createRange();
    range.selectNodeContents(el);
    getSelection()?.removeAllRanges();
    getSelection()?.addRange(range);
  });

  await page.keyboard.press("Control+Shift+C");

  await expect
    .poll(() => shownToasts(page), { timeout: 10_000 })
    .toContainEqual(expect.objectContaining({ title: "Copied" }));
  await expect.poll(() => said(page)).toContain("Copied");
});

test("renaming a tab is announced to a screen reader", async ({ page }) => {
  await page.locator(".wt-tab-active").first().focus();

  await page.keyboard.press("F2");
  await expect(page.locator(":focus")).toHaveAttribute("aria-label", "Rename terminal");
  await expect.poll(() => said(page)).toContainEqual(expect.stringMatching(/^Renaming /));

  await page.keyboard.press("Escape");
  await expect.poll(() => said(page)).toContainEqual(expect.stringMatching(/^Rename cancelled/));
});
