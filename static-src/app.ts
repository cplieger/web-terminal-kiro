import { announce, installAnnouncer } from "@cplieger/ui/announce";
import { toast } from "@cplieger/ui/toast";
import {
  createTerminal,
  localScrollbackStorage,
  type CreateTerminalOptions,
} from "@cplieger/web-terminal-ui";
import { settingsMenu } from "@cplieger/web-terminal-ui/features/settings-menu";
import { presetAgentTabbed } from "@cplieger/web-terminal-ui/presets";
import type { PublicThemeToken } from "@cplieger/web-terminal-ui/style-contract";

import { imagePaste } from "./image-paste.js";

// The one brand accent. static/index.html's <meta name="theme-color">, its
// #loading critical CSS, and static/manifest.json's theme_color (#c099ff) cannot
// read this module and must be kept in sync by hand; app.test.ts's brand-accent
// parity test fails if they drift.
const ACCENT_HSL_COMPONENTS = "263.1683 100% 80%";

// A stylesheet failure does not stop app.js from evaluating. If the inline
// watchdog already converted #loading into a recovery dialog, do not let the
// UI kernel remove that dialog when its first frame renders.
const loading = document.getElementById("loading");
if (loading?.hasAttribute("data-bootstrap-fatal")) {
  throw new Error(
    "web-terminal-kiro: bootstrap watchdog already reported a fatal resource failure",
  );
}

// No signal: the page's live regions stay for the tab's lifetime.
installAnnouncer();

// ui's handle.update takes the whole options again, so the base rides along,
// busy included: ui draws a busy update without saying it.
const terminalToast: NonNullable<CreateTerminalOptions["toast"]> = ({
  message,
  ms,
  sticky,
  busy,
  severity,
}) => {
  // Keys stay absent rather than undefined (exactOptionalPropertyTypes).
  const base = {
    ...(severity === undefined ? {} : { kind: severity }),
    ...(ms === undefined ? {} : { life: ms }),
    ...(sticky === undefined ? {} : { sticky }),
    ...(busy === undefined ? {} : { busy }),
  };
  const handle = toast({ ...base, title: message });
  return {
    update: (next) => {
      handle.update({ ...base, title: next });
    },
    dismiss: () => {
      handle.dismiss();
    },
  };
};

const options: CreateTerminalOptions = {
  // Every session is an agent reporting OSC 9;4, so show its activity dot from
  // creation. attentionIcons additionally requires static/ to serve
  // favicon-{input,done,alert} in all three icon formats (app.test.ts asserts
  // this), and the icons must be regenerated if a --status-* token below changes.
  // imagePaste comes first so its Ctrl+Shift+V handler outranks the preset's
  // text-only clipboard one.
  features: () => [
    imagePaste(),
    ...presetAgentTabbed({ attentionIcons: true, settings: settingsMenu() }),
  ],
  // Restore each tab's scrollback from localStorage instead of pulling it back
  // over the wire; @cplieger/web-terminal-ui's docs/scrollback-persistence.md
  // has the mechanism, and docs/hardening.md "Stored scrollback" states what
  // this puts on the device.
  persistScrollback: localScrollbackStorage(),
  split: true,
  announce,
  toast: terminalToast,
  // web-terminal-kiro's purple theme. --status-working is the sRGB hex #c6a0ff
  // because its siblings' formula, oklch(78% 0.15 300deg), is outside both sRGB
  // and Display P3, so most displays show a gamut-mapped color that varies with
  // the display.
  theme: {
    "--accent": `hsl(${ACCENT_HSL_COMPONENTS})`,
    "--tab-hover-bg": `hsl(${ACCENT_HSL_COMPONENTS} / 16%)`,
    "--tab-active-bg": `hsl(${ACCENT_HSL_COMPONENTS} / 32%)`,
    "--tab-active-fg": "#fff",
    // violet = thinking, green = done, yellow = action required; --status-failed
    // keeps the library's red (deliberately NOT part of that family — the one
    // state that must read as a break, not a sibling).
    "--status-working": "#c6a0ff",
    "--status-done": "oklch(78% 0.15 150deg)",
    "--status-input": "oklch(78% 0.15 95deg)",
    "--status-failed": "#dc2626",
  } satisfies Partial<Record<PublicThemeToken, string>>,
};

// Assigned rather than spread into the options literal: a spread-introduced key
// is not "fresh" to TypeScript's excess-property check, so a typo or a removed
// option would compile silently. The `if` keeps the key ABSENT rather than
// undefined (exactOptionalPropertyTypes).
if (loading) {
  options.loading = loading;
}

createTerminal("#terminal", options);
