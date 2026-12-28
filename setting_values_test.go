package main

import (
	"os"
	"strings"
	"testing"
)

// A mistake in a compose file can put a password into any setting, so no line of
// a start may show what a setting holds, and a setting it cannot use is named.
// Each case is a whole start of the real program, which its last setting ends.
func TestAStartShowsNoSettingsValue(t *testing.T) {
	const value = "pa55-in-the-wrong-place"
	run := func(t *testing.T, named, silent []string) {
		for _, key := range append(named, silent...) {
			t.Setenv(key, "/"+value+":"+value) // no path, number, address or host
		}
		stderr, _, code := runMainChild(t)
		if code == 0 {
			t.Errorf("exit status = 0, want a refused start")
		}
		if strings.Contains(stderr, value) {
			t.Errorf("the log shows the value: %s", stderr)
		}
		for _, key := range named {
			if !strings.Contains(stderr, key) {
				t.Errorf("the log does not name %s: %s", key, stderr)
			}
		}
	}
	t.Run("the folder", func(t *testing.T) { run(t, []string{"WORK_DIR"}, nil) })
	t.Run("everything else", func(t *testing.T) {
		if _, err := os.Stat(configMountDir); err == nil {
			t.Skipf("%s exists: the real server would use what lies there", configMountDir)
		}
		t.Setenv("WORK_DIR", t.TempDir())
		run(t, []string{
			"ALLOWED_HOSTS", "TRUSTED_PROXIES", "SCROLLBACK", "MAX_SESSIONS", "LOG_LEVEL",
			"TOOL_CATALOG_REFRESH", "KIRO_CLI_SANDBOX", "KIRO_CLI_HIGH_THROUGHPUT", "LISTEN_ADDR",
		}, []string{
			"KIRO_CLI_CHAT_ARGS", "TOOL_CATALOG_URL", "GH_TOKEN",
		})
	})
	t.Run("the file with the token", func(t *testing.T) {
		t.Setenv("WORK_DIR", t.TempDir())
		t.Setenv("GH_TOKEN", "")
		run(t, []string{"GH_TOKEN_FILE"}, nil)
	})
}
