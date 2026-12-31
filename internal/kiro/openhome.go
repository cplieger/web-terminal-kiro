package kiro

import (
	"errors"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/cplieger/go/core/filesafe"
)

// unproven is a reach that could not be found out.
const unproven = "unproven"

// grants names who can reach a folder beside its owner, the widest first, in the words of
// health.DataReachWide.
var grants = []struct {
	name string
	who  filesafe.PrincipalClass
}{
	{"acl_everyone", filesafe.PrincipalEveryone},
	{"acl_group", filesafe.PrincipalNamedGroup | filesafe.PrincipalOwningGroup},
	{"acl_user", filesafe.PrincipalNamedUser},
	{"other", filesafe.PrincipalOtherBits},
	{"group", filesafe.PrincipalGroupBits},
}

func grantOf(r *filesafe.Reach) string {
	for _, g := range grants {
		if r.Kind != filesafe.ReachUnproven && r.Principals&g.who != 0 {
			return g.name
		}
	}
	return unproven
}

// HomeReach says who beside this program can reach home, the folder on the /config
// volume that holds the sign-ins and keys, and warns once when somebody can: "" for
// nobody, else the grant of health.DataReachWide. The server
// starts all the same: who may use the disk is its owner's decision. entrypoint.sh
// made the folder private where the disk let it. A home that does not lead to the
// volume mounted at mount, as outside the container, is not judged.
func HomeReach(home, mount string) string {
	folder, err := filepath.EvalSymlinks(home)
	if err != nil {
		folder = filepath.Clean(home)
	}
	if !strings.HasPrefix(folder, mount+"/") {
		return ""
	}
	return judgeHome(folder)
}

func judgeHome(home string) string {
	reach, err := filesafe.CheckDataDir(home)
	switch {
	case errors.Is(err, filesafe.ErrNotOwned):
		slog.Warn("kiro.home.reachable", "detail", "Another account can reach the folder with your sign-ins and keys.",
			"dir", home, "reach", "directory owned by another account", "hint", homeHint)
		return unproven
	case err != nil:
		slog.Warn("kiro.home.reach_unknown", "detail", "Nobody can tell who reaches the folder with your sign-ins and keys.",
			"dir", home, "error", err, "hint", homeHint)
		return unproven
	case reach != nil:
		slog.Warn("kiro.home.reachable", "detail", "Another account can reach the folder with your sign-ins and keys.",
			"dir", home, "reach", reach.String(), "hint", homeHint)
		return grantOf(reach)
	}
	return ""
}

const homeHint = "give the folder to the user this container runs as, and to nobody else. On an SMB share, mount it with dir_mode=0700,file_mode=0700, since programs run from it. Or keep /config on a disk of its own"
