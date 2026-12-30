package main

import (
	"errors"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/cplieger/go/core/filesafe"
)

// homeShared is the health answer's home value while another account can reach
// HOME, or while that could not be found out.
const homeShared = "shared"

// homeState says whether another account can reach home, the folder on the /config
// volume that holds the sign-ins and keys, and warns once when one can. The server
// starts all the same: who may use the disk is its owner's decision. entrypoint.sh
// made the folder private where the disk let it. A home that does not lead to the
// volume mounted at mount, as outside the container, is not judged.
func homeState(home, mount string) string {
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
		slog.Warn("another account can reach the folder with your sign-ins and keys",
			"dir", home, "reach", "directory owned by another account", "hint", homeHint)
	case err != nil:
		slog.Warn("who can reach the folder with your sign-ins and keys could not be found out",
			"dir", home, "error", err, "hint", homeHint)
	case reach != nil:
		slog.Warn("another account can reach the folder with your sign-ins and keys",
			"dir", home, "reach", reach.String(), "hint", homeHint)
	default:
		return ""
	}
	return homeShared
}

const homeHint = "give the folder to the user this container runs as, and to nobody else. On an SMB share, mount it with dir_mode=0700,file_mode=0700, since programs run from it. Or keep /config on a disk of its own"
