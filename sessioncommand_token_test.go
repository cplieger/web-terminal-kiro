package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The tab token is for the chat that reports; the sign-in commands before it never see it.
func TestSessionCommand_tokenReachesOnlyChat(t *testing.T) {
	dir := t.TempDir()
	cliPath := filepath.Join(dir, "fake kiro-cli")
	seen := filepath.Join(dir, "seen")
	stub := `#!/bin/sh
printf '%s=%s\n' "$1" "${OSC7577_TOKEN-unset}" >> '` + seen + `'
case "$1" in
whoami) exit 1 ;;
esac
exit 0
`
	if err := os.WriteFile(cliPath, []byte(stub), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	argv := sessionCommand(cliPath)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- test executes its own wrapper
	cmd.Env = append(os.Environ(), programResumeTokenEnv+"=tab-token")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wrapper run: %v\noutput: %s", err, out)
	}
	got, err := os.ReadFile(seen) // #nosec G304 -- test-owned temp path
	if err != nil {
		t.Fatal(err)
	}
	want := "whoami=unset\nlogin=unset\nchat=tab-token\n"
	if string(got) != want {
		t.Errorf("token seen by each child:\n%s\nwant:\n%s", got, want)
	}
}

// A server started inside an OSC 7577 terminal drops that terminal's token before it starts
// any helper, so a probe or an install never holds it.
func TestStripInheritedResumeToken(t *testing.T) {
	t.Setenv(programResumeTokenEnv, "outer-token")
	stripInheritedResumeToken()
	out, err := runSandboxCommand(t.Context(), "/bin/sh", "-c", `printf '%s' "${OSC7577_TOKEN-unset}" >&2`)
	if err != nil {
		t.Fatalf("helper run: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "unset" {
		t.Errorf("a helper started after the strip saw OSC7577_TOKEN=%q, want it unset", got)
	}
}
