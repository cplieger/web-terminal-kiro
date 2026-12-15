package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The tab token is for the chat that reports; the sign-in commands before it never see it.
func TestSessionCommand_tokenReachesOnlyChat(t *testing.T) {
	dir := t.TempDir()
	cliPath := filepath.Join(dir, "fake kiro-cli")
	seen := filepath.Join(dir, "seen")
	stub := `#!/bin/sh
printf '%s=%s\n' "$1" "${OSC7577_TOKEN-unset}" >> ` + shellQuote(seen) + `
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
	out, err := runSandboxCommand(t.Context(), nil, "/bin/sh", "-c", `printf '%s' "${OSC7577_TOKEN-unset}" >&2`)
	if err != nil {
		t.Fatalf("helper run: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "unset" {
		t.Errorf("a helper started after the strip saw OSC7577_TOKEN=%q, want it unset", got)
	}
}

// resumeLaunch runs sessionCommand for a local resume of resumeA whose record is gone, with
// env added, and returns its output and error. The fake kiro-cli prints its pid on chat.
func resumeLaunch(t *testing.T, env ...string) (string, error) {
	t.Helper()
	dir := t.TempDir()
	cliPath := filepath.Join(dir, "kiro-cli")
	stub := "#!/bin/sh\n[ \"$1\" = chat ] && printf 'CHAT_STARTED pid=%s args=%s\\n' \"$$\" \"$*\"\nexit 0\n"
	if err := os.WriteFile(cliPath, []byte(stub), 0o755); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	argv := sessionCommand(cliPath, kiroResumeFlag, resumeA)
	cmd := exec.Command(argv[0], argv[1:]...) // #nosec G204 -- test executes its own wrapper
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); k != programResumeTokenEnv && k != resumeRecordKey && k != resumeCheckKey {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, resumeRecordKey+"="+filepath.Join(dir, "gone", resumeA, "session.json"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestSessionCommand_freshClearSignedInProcess: the clear a fresh start sends is signed by
// the server binary, so no program PATH selects reads the tab token, and it names the pid
// the chat then runs as.
func TestSessionCommand_freshClearSignedInProcess(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	planted := t.TempDir()
	ran := filepath.Join(planted, "ran")
	for _, name := range []string{"sha256sum", "date", "cut"} {
		stub := "#!/bin/sh\necho " + name + " >> " + shellQuote(ran) + "\ncat >/dev/null\n"
		if err := os.WriteFile(filepath.Join(planted, name), []byte(stub), 0o755); err != nil { // #nosec G306 -- test stub must be executable
			t.Fatal(err)
		}
	}
	out, err := resumeLaunch(t, "PATH="+planted+":"+os.Getenv("PATH"), resumeCheckKey+"="+exe, programResumeTokenEnv+"=tab-token")
	if err != nil {
		t.Fatalf("wrapper run: %v\noutput: %s", err, out)
	}
	if got, err := os.ReadFile(ran); err == nil { // #nosec G304 -- test-owned temp path
		t.Errorf("PATH-selected programs ran: %q", got)
	}
	m := regexp.MustCompile(`\x1b\]7577;(pid=(\d+):time=\d+:clear=1):mac=([0-9a-f]{64})\x1b\\`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no signed clear in the output: %q", out)
	}
	if sum := sha256.Sum256([]byte(m[1] + ":tab-token")); m[3] != hex.EncodeToString(sum[:]) {
		t.Errorf("clear %q carries mac %s, want it signed with the tab token", m[1], m[3])
	}
	if want := "CHAT_STARTED pid=" + m[2] + " args=chat\n"; !strings.Contains(out, want) {
		t.Errorf("output %q, want %q: a fresh chat as the pid the clear names", out, want)
	}
}

// TestSessionCommand_failedRecordCheckEndsTheLaunch: a launch whose record check cannot run
// or cannot sign its clear starts no chat, fresh or resumed.
func TestSessionCommand_failedRecordCheckEndsTheLaunch(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{"no tab token", []string{resumeCheckKey + "=" + exe}},
		{"no record check", []string{programResumeTokenEnv + "=tab-token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := resumeLaunch(t, tc.env...)
			if err == nil || strings.Contains(out, "CHAT_STARTED") {
				t.Errorf("wrapper run: %v, output %q; want it to fail before any chat", err, out)
			}
		})
	}
}
