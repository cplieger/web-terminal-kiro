package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"
)

func listenOn(t *testing.T, addr string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("%s is not usable here: %v", addr, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func portOf(ln net.Listener) string {
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

// 127.0.0.2 stands for an outside address: nothing bound there answers on 127.0.0.1.
func TestServeToolCommands_answersThemAloneBesideAnAddressOfItsOwn(t *testing.T) {
	t.Setenv("ALLOWED_HOSTS", "webterm.example.com")
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	ln := listenOn(t, "127.0.0.2:0")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	serveToolCommands(ctx, ln, &http.Server{Handler: buildHandler(mux, nil, "", allowedHosts()), ReadHeaderTimeout: time.Second})

	base := "http://" + net.JoinHostPort(ownLoopback, portOf(ln))
	for path, want := range map[string]int{
		toolsPath:                       http.StatusTeapot,
		toolsPath + "/gh":               http.StatusTeapot,
		kiroRescanPath:                  http.StatusTeapot,
		toolsPath + "x":                 http.StatusNotFound,
		"/":                             http.StatusNotFound,
		healthPath:                      http.StatusNotFound,
		"/api/sessions":                 http.StatusNotFound,
		toolsPath + "/%2e%2e/sessions":  http.StatusBadRequest,
		toolsPath + "/..%2f../sessions": http.StatusBadRequest,
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, want)
		}
	}
}

func TestServeToolCommands_leavesABindThatAnswersThereAlone(t *testing.T) {
	for _, addr := range []string{":0", "127.0.0.1:0"} {
		// A second listener on the port would fail and warn.
		logs := captureTextLog(t)
		serveToolCommands(t.Context(), listenOn(t, addr), &http.Server{ReadHeaderTimeout: time.Second})
		if logs.Len() != 0 {
			t.Errorf("bound to %q, the log says %q, want nothing", addr, logs.String())
		}
	}
}

func TestServeToolCommands_warnsWhenThePortIsTaken(t *testing.T) {
	taken := listenOn(t, "127.0.0.1:0")
	ln := listenOn(t, "127.0.0.2:"+portOf(taken))
	logs := captureTextLog(t)
	serveToolCommands(t.Context(), ln, &http.Server{ReadHeaderTimeout: time.Second})
	if !bytes.Contains(logs.Bytes(), []byte("LISTEN_ADDR")) || bytes.Contains(logs.Bytes(), []byte(portOf(taken))) {
		t.Errorf("the log says %q, want LISTEN_ADDR named and no port", logs.String())
	}
}
