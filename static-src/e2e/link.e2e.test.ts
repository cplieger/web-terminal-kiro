import { expect, test } from "@playwright/test";

// OSC 8 links render as links only where @cplieger/ui/link's gate admits their
// destination. The engine imports that module, so an importmap without it fails
// the page's module graph, nothing renders and every check here fails.
// Needs the session fixture-bin/kiro-cli prints: start the dev binary with
// static-src/e2e/fixture-bin first on its PATH.

let problems: string[];

test.beforeEach(async ({ page }) => {
  problems = [];
  page.on("console", (msg) => {
    if (msg.type() === "error") {
      problems.push(`console: ${msg.text()}`);
    }
  });
  page.on("pageerror", (err) => problems.push(`exception: ${err.message}`));
  await page.goto("/", { waitUntil: "load" });
});

test("only the link the gate admits renders as a link", async ({ page }) => {
  const output = page.locator(".term-output").first();
  await expect(output, "the fixture rendered").toContainText("LINKS-DONE", { timeout: 15_000 });

  const links = output.locator("a");
  await expect(links, "the https link is the one link on screen").toHaveCount(1);
  const link = links.first();
  await expect(link).toHaveText("open-ok");
  // The gate's normalised href, not the raw :443 URI the fixture sent.
  await expect(link).toHaveAttribute("href", "https://example.com/ok");
  await expect(link).toHaveClass("term-link");
  await expect(link).toHaveAttribute("target", "_blank");
  await expect(link).toHaveAttribute("rel", "noopener noreferrer");

  for (const label of ["open-js", "open-user"]) {
    const row = output.locator(":scope > :not(.term-trim-marker)", { hasText: label });
    await expect(row, `${label} is on screen`).toHaveCount(1);
    await expect(row.locator("a"), `${label} is plain text`).toHaveCount(0);
  }
  expect(problems, "console errors and exceptions").toEqual([]);
});
