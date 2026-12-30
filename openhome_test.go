package main

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
)

// TestJudgeHome pins that the folder with the sign-ins and keys is reported while
// another account can reach it, by name and in one warning, and never while it is
// private. Serial: capture.Default swaps the default logger.
func TestJudgeHome(t *testing.T) {
	for name, tc := range map[string]struct {
		mode os.FileMode
		want string
	}{
		"private":               {0o700, ""},
		"readable by its group": {0o750, homeShared},
		"writable by everybody": {0o777, homeShared},
	} {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)
			home := filepath.Join(t.TempDir(), "home")
			if err := os.Mkdir(home, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(home, tc.mode); err != nil {
				t.Fatal(err)
			}
			if got := judgeHome(home); got != tc.want {
				t.Errorf("judgeHome at %o = %q, want %q", tc.mode, got, tc.want)
			}
			want := 0
			if tc.want != "" {
				want = 1
			}
			if got := records.CountLevel(slog.LevelWarn, "another account can reach the folder"); got != want {
				t.Errorf("log = %q, want %d warnings (got %d)", records.Messages(), want, got)
			}
		})
	}

	t.Run("owned by another account", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("giving a folder away needs root")
		}
		records := capture.Default(t)
		home := t.TempDir()
		if err := os.Chown(home, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		if got := judgeHome(home); got != homeShared {
			t.Errorf("judgeHome = %q, want %q", got, homeShared)
		}
		if got := records.CountLevel(slog.LevelWarn, "another account can reach the folder"); got != 1 {
			t.Errorf("log = %q, want the warning that another account can reach it", records.Messages())
		}
	})

	t.Run("not to be judged", func(t *testing.T) {
		records := capture.Default(t)
		if got := judgeHome(filepath.Join(t.TempDir(), "absent")); got != homeShared {
			t.Errorf("judgeHome of a folder nobody can judge = %q, want %q", got, homeShared)
		}
		if got := records.CountLevel(slog.LevelWarn, "could not be found out"); got != 1 {
			t.Errorf("log = %q, want one warning", records.Messages())
		}
	})
}

// TestHomeState_outsideTheVolume pins that a home of the person who runs the server
// outside the container is not judged.
func TestHomeState_outsideTheVolume(t *testing.T) {
	records := capture.Default(t)
	home := t.TempDir()
	if err := os.Chmod(home, 0o777); err != nil {
		t.Fatal(err)
	}
	if got := homeState(home, configMountDir); got != "" || len(records.Records()) != 0 {
		t.Errorf("homeState = %q with log %q, want nothing", got, records.Messages())
	}
}

// TestHomeState_underAnotherName pins that a HOME that reaches the volume through a
// link, which entrypoint.sh accepts, is judged like the folder itself.
func TestHomeState_underAnotherName(t *testing.T) {
	capture.Default(t)
	mount, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(mount, "home"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(mount, "home"), 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(mount, alias); err != nil {
		t.Fatal(err)
	}
	if got := homeState(filepath.Join(alias, "home"), mount); got != homeShared {
		t.Errorf("homeState = %q, want %q", got, homeShared)
	}
}

// TestHealth_homeField pins that /healthz carries the shared home beside either
// verdict and leaves the status code alone.
func TestHealth_homeField(t *testing.T) {
	for _, ready := range []bool{true, false} {
		deps := newTestDeps(ready)
		deps.home = homeShared
		rec := httptest.NewRecorder()
		handleHealth(deps)(rec, httptest.NewRequest(http.MethodGet, healthPath, http.NoBody))
		want := http.StatusOK
		if !ready {
			want = http.StatusServiceUnavailable
		}
		if rec.Code != want || !strings.Contains(rec.Body.String(), `"home":"shared"`) {
			t.Errorf("ready %v: /healthz = %d %s, want %d with home shared", ready, rec.Code, rec.Body, want)
		}
	}
}
