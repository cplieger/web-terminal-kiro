package kiro

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/slogx/capture"
)

// TestJudgeHome pins that the folder with the sign-ins and keys is reported while
// another account can reach it, by name and in one warning, and never while it is
// private. Serial: capture.Default swaps the default logger.
func TestJudgeHome(t *testing.T) {
	for name, tc := range map[string]struct {
		mode os.FileMode
		want []string // by the mode, and on a disk that answers with a list
	}{
		"private":               {0o700, []string{""}},
		"readable by its group": {0o750, []string{"group", "acl_group"}},
		"writable by everybody": {0o777, []string{"other", "acl_everyone"}},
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
			got := judgeHome(home)
			if !slices.Contains(tc.want, got) {
				t.Errorf("judgeHome at %o = %q, want %q", tc.mode, got, tc.want)
			}
			want := 0
			if got != "" {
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
		if got := judgeHome(home); got != unproven {
			t.Errorf("judgeHome = %q, want %q", got, unproven)
		}
		if got := records.CountLevel(slog.LevelWarn, "another account can reach the folder"); got != 1 {
			t.Errorf("log = %q, want the warning that another account can reach it", records.Messages())
		}
	})

	t.Run("not to be judged", func(t *testing.T) {
		records := capture.Default(t)
		if got := judgeHome(filepath.Join(t.TempDir(), "absent")); got != unproven {
			t.Errorf("judgeHome of a folder nobody can judge = %q, want %q", got, unproven)
		}
		if got := records.CountLevel(slog.LevelWarn, "could not be found out"); got != 1 {
			t.Errorf("log = %q, want one warning", records.Messages())
		}
	})
}

// TestHomeReach_outsideTheVolume pins that a home of the person who runs the server
// outside the container is not judged.
func TestHomeReach_outsideTheVolume(t *testing.T) {
	records := capture.Default(t)
	home := t.TempDir()
	if err := os.Chmod(home, 0o777); err != nil {
		t.Fatal(err)
	}
	if got := HomeReach(home, "/config"); got != "" || len(records.Records()) != 0 {
		t.Errorf("HomeReach = %q with log %q, want nothing", got, records.Messages())
	}
}

// TestHomeReach_underAnotherName pins that a HOME that reaches the volume through a
// link, which entrypoint.sh accepts, is judged like the folder itself.
func TestHomeReach_underAnotherName(t *testing.T) {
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
	if got := HomeReach(filepath.Join(alias, "home"), mount); got == "" || got == unproven {
		t.Errorf("HomeReach = %q, want who can reach it", got)
	}
}

// The widest of several is named, and what could not be shown to be private counts as such.
func TestGrantOf(t *testing.T) {
	for want, r := range map[string]filesafe.Reach{
		"other":        {Kind: filesafe.ReachDir, Principals: filesafe.PrincipalGroupBits | filesafe.PrincipalOtherBits},
		"group":        {Kind: filesafe.ReachDir, Principals: filesafe.PrincipalGroupBits},
		"acl_everyone": {Kind: filesafe.ReachDir, Principals: filesafe.PrincipalEveryone | filesafe.PrincipalNamedUser},
		"acl_group":    {Kind: filesafe.ReachDir, Principals: filesafe.PrincipalOwningGroup | filesafe.PrincipalNamedUser},
		"acl_user":     {Kind: filesafe.ReachDir, Principals: filesafe.PrincipalNamedUser},
		unproven:       {Kind: filesafe.ReachUnproven, Principals: filesafe.PrincipalGroupBits},
	} {
		if got := grantOf(&r); got != want {
			t.Errorf("grantOf(%s) = %q, want %q", r, got, want)
		}
	}
}
