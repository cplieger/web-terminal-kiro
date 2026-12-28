package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A first start downloads kiro-cli for minutes. Until it is there the page and
// /healthz answer and say so, and only a new tab waits. The stand-in's version
// check holds the installation until the test lets it go on.
func TestPortAnswersWhileKiroCLIIsBeingInstalled(t *testing.T) {
	if _, err := os.Stat(configMountDir); err == nil {
		t.Skipf("%s exists: the real server would use what lies there", configMountDir)
	}
	fixture := newNSEnv(t)
	hold := filepath.Join(t.TempDir(), "install-may-go-on")
	fixture.writeScript(filepath.Join(fixture.plantOwnVersion(), nsTool), `case "$1" in --version)
  i=0
  while [ ! -e '`+hold+`' ] && [ $i -lt 600 ]; do i=$((i + 1)); sleep 0.05; done
  printf 'kiro-cli `+nsVersion+`\n' ;;
esac
`)

	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	addr := free.Addr().String()
	if err := free.Close(); err != nil {
		t.Fatalf("free the port: %v", err)
	}
	server := exec.CommandContext(t.Context(), os.Args[0], mainChildArg) // #nosec G204 -- the test binary itself
	server.Env = append(os.Environ(), mainChildEnv+"=1",
		"LISTEN_ADDR="+addr, "WORK_DIR="+t.TempDir(), "HOME="+t.TempDir(), "TOOL_CATALOG_REFRESH=off",
		"KIRO_CLI_TOOLS_DIR="+fixture.tools, "KIRO_CLI_VERSION="+nsVersion,
		"KIRO_CLI_SHA256="+strings.Repeat("a", 64), "KIRO_CLI_SHA256_ARM64="+strings.Repeat("b", 64))
	var log bytes.Buffer
	server.Stderr = &log
	server.Cancel = func() error { return server.Process.Signal(syscall.SIGTERM) }
	server.WaitDelay = 2 * shutdownGrace
	if err := server.Start(); err != nil {
		t.Fatalf("start the server: %v", err)
	}
	ended := make(chan struct{})
	go func() { _ = server.Wait(); close(ended) }()
	t.Cleanup(func() { // the context is cancelled by now, which ends the server
		<-ended
		if t.Failed() {
			t.Logf("the server's log:\n%s", log.String())
		}
	})

	client := &http.Client{Timeout: 5 * time.Second}
	ask := func(method, path string) (int, []byte, error) {
		req, err := http.NewRequestWithContext(t.Context(), method, "http://"+addr+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		resp, err := client.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp.StatusCode, body, err
	}
	// waitHealth polls /healthz until it answers with want.
	waitHealth := func(want int) healthBody {
		t.Helper()
		var code int
		var body []byte
		var err error
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if code, body, err = ask(http.MethodGet, healthPath); err == nil && code == want {
				var h healthBody
				if err := json.Unmarshal(body, &h); err != nil {
					t.Fatalf("%s answered %q: %v", healthPath, body, err)
				}
				return h
			}
			select {
			case <-ended:
				t.Fatal("the server ended")
			default:
			}
		}
		t.Fatalf("%s last answered %d %s (%v), want %d", healthPath, code, body, err, want)
		return healthBody{}
	}

	if h := waitHealth(http.StatusServiceUnavailable); !slices.Contains(h.Reasons, reasonInstalling) {
		t.Errorf("reasons = %q during the installation, want %q among them", h.Reasons, reasonInstalling)
	}
	if code, body, err := ask(http.MethodGet, "/"); err != nil || code != http.StatusOK || len(body) == 0 {
		t.Errorf("the page answered %d with %d bytes (%v) during the installation, want it served", code, len(body), err)
	}
	if code, body, err := ask(http.MethodPost, "/api/sessions"); err != nil || code != http.StatusServiceUnavailable {
		t.Errorf("a new tab answered %d %s (%v) during the installation, want 503", code, body, err)
	}

	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatalf("let the installation go on: %v", err)
	}
	waitHealth(http.StatusOK)
}
