package kiro

import (
	"log/slog"
	"os"
	"path/filepath"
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
		"readable by its group": {0o750, HomeShared},
		"writable by everybody": {0o777, HomeShared},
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
		if got := judgeHome(home); got != HomeShared {
			t.Errorf("judgeHome = %q, want %q", got, HomeShared)
		}
		if got := records.CountLevel(slog.LevelWarn, "another account can reach the folder"); got != 1 {
			t.Errorf("log = %q, want the warning that another account can reach it", records.Messages())
		}
	})

	t.Run("not to be judged", func(t *testing.T) {
		records := capture.Default(t)
		if got := judgeHome(filepath.Join(t.TempDir(), "absent")); got != HomeShared {
			t.Errorf("judgeHome of a folder nobody can judge = %q, want %q", got, HomeShared)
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
	if got := HomeState(home, "/config"); got != "" || len(records.Records()) != 0 {
		t.Errorf("HomeState = %q with log %q, want nothing", got, records.Messages())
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
	if got := HomeState(filepath.Join(alias, "home"), mount); got != HomeShared {
		t.Errorf("HomeState = %q, want %q", got, HomeShared)
	}
}
