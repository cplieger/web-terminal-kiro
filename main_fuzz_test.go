package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/cplieger/go/slogx/capture"
	"github.com/cplieger/toolbelt/v3"
)

// FuzzSessionCommandNeverSplices generalizes the ONE property that makes the
// per-session PTY argv safe: neither the cli path nor an operator-supplied
// KIRO_CLI_CHAT_ARGS flag is ever interpolated into the guard script. Both ride
// the positional params (`$0` and `"$@"`), so a value carrying spaces, quotes,
// newlines, NULs or command substitution reaches `kiro-cli chat` verbatim and can
// never become shell syntax.
//
// The existing tests pin that with three fixed flags and one hand-picked
// `$(touch ...)` payload; this asserts it for arbitrary bytes at ~60k exec/s, so
// the weekly coverage-guided run explores the metacharacter space the hand-picked
// cases cannot. Three invariants: the script is byte-identical for every input
// (no splicing), each argument survives as its own element (no joining or
// re-quoting), and the element count is exact (nothing dropped or added).
func FuzzSessionCommandNeverSplices(f *testing.F) {
	f.Add("/config/tools/kiro-cli-versions/2.14.2/kiro-cli", "--tui")
	f.Add("/opt/kiro cli/kiro-cli", "$(touch /tmp/pwned)")
	f.Add("", "")
	f.Add("kiro-cli", "'; rm -rf / #")
	f.Add("kiro-cli", "--effort\nhigh")
	f.Add("kiro-cli", "\x00--tui")
	f.Add("$0", "$@")

	// The script the wrapper must return for EVERY input, captured once from a
	// call whose values appear nowhere in it.
	script := sessionCommand("baseline")[2]
	if !strings.Contains(script, `exec "$0" chat "$@"`) {
		f.Fatalf("guard script no longer forwards the positional params to chat only: %q", script)
	}

	f.Fuzz(func(t *testing.T, cliPath, arg string) {
		argv := sessionCommand(cliPath, arg, arg)

		if len(argv) != 6 { // /bin/sh -c <script> <cliPath> + two chat args
			t.Fatalf("len(argv) = %d, want 6; every chat arg must survive as its own element", len(argv))
		}
		if argv[0] != "/bin/sh" || argv[1] != "-c" {
			t.Errorf("argv[:2] = %q, want the /bin/sh -c wrapper", argv[:2])
		}
		if argv[2] != script {
			t.Errorf("the guard script changed with the inputs, so a path or flag was spliced into it instead of riding the positional params:\n got %q\nwant %q", argv[2], script)
		}
		if argv[3] != cliPath {
			t.Errorf("argv[3] = %q, want the cli path verbatim as $0", argv[3])
		}
		if argv[4] != arg || argv[5] != arg {
			t.Errorf("chat args = %q, want %q twice, verbatim", argv[4:], arg)
		}
	})
}

// FuzzParseCatalogRefresh asserts, for arbitrary bytes, that no supplied
// TOOL_CATALOG_REFRESH value reaches a log record and that the result is 0 (the
// schedule off) or inside [toolbelt.MinCatalogRefresh, toolbelt.MaxCatalogRefresh].
// The table of exact outcomes is TestParseCatalogRefreshOutcomes in main_test.go.
// Serial: capture.Default mutates the process-global default logger.
func FuzzParseCatalogRefresh(f *testing.F) {
	for _, seed := range []string{
		"", "off", "disabled", "24h", "24H", "0", "0s", "-5m", "5min", "abc",
		" 90m ", "OFF", "1h30m", "\x00", "1e3s", "30m", "721h", "d\u0130sabled",
	} {
		f.Add(seed)
	}
	// Every record the parser may write, message and attribute values alike, is
	// fixed text, so a record outside this set is one a supplied value reached.
	allowed := map[string]bool{
		"unusable " + catalogRefreshKey + "; using the built-in catalog refresh cadence": true,
		catalogRefreshKey + " is below the minimum; using the minimum":                   true,
		catalogRefreshKey + " is above the maximum; using the maximum":                   true,
		`use a Go duration (e.g. 24h, 90m) or "off" to disable the schedule`:             true,
		toolbelt.MinCatalogRefresh.String():                                              true,
		toolbelt.MaxCatalogRefresh.String():                                              true,
	}
	f.Fuzz(func(t *testing.T, raw string) {
		records := capture.Default(t)
		got := parseCatalogRefresh(raw)
		if got != 0 && (got < toolbelt.MinCatalogRefresh || got > toolbelt.MaxCatalogRefresh) {
			t.Fatalf("parseCatalogRefresh(%q) = %v, want 0 or within [%v, %v]",
				raw, got, toolbelt.MinCatalogRefresh, toolbelt.MaxCatalogRefresh)
		}
		for _, r := range records.Records() {
			if !allowed[r.Message] {
				t.Fatalf("parseCatalogRefresh(%q) logged message %q, which is not fixed text", raw, r.Message)
			}
			r.Attrs(func(a slog.Attr) bool {
				if !allowed[a.Value.Resolve().String()] {
					t.Fatalf("parseCatalogRefresh(%q) logged %s=%q, which is not fixed text", raw, a.Key, a.Value)
				}
				return true
			})
		}
	})
}
