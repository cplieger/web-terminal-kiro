package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/cplieger/go/kirocli"
)

// resumeCheckArg runs the server binary as sessionCommand's record check, at the path in
// resumeCheckKey: an absolute path the image controls, so the tab token reaches no program
// PATH selects.
const resumeCheckArg = "resume-check"

// resumeCheckKey names the server binary a local resume's launch runs as its record check.
const resumeCheckKey = "WT_RESUME_CHECK"

// resumeCheckFresh is resumeCheck's exit code for a record kiro-cli would not load locally;
// sessionCommand then drops --resume-id. Any other non-zero code ends the launch.
const resumeCheckFresh = 3

// resumeCheckMain is resumeCheck for the launching shell, the parent of this process.
func resumeCheckMain() int {
	return resumeCheck(os.Stdout, os.Getenv(resumeRecordKey), os.Getenv(programResumeTokenEnv), os.Getppid(), time.Now())
}

// resumeCheck returns 0 when kirocli.ReadSessionRecord reads the session.json at record as the
// conversation its directory is named for, below a hash directory that is not a link: kiro-cli
// 3.8.0 refuses a linked one (tui.js rwt). Otherwise it writes to w an OSC 7577 clear signed
// with token for pid, so the tab stops saving the conversation, and returns resumeCheckFresh;
// it returns 1 when it cannot write that clear.
// https://www.superlogical.com/rex/docs/build/program-resume
func resumeCheck(w io.Writer, record, token string, pid int, now time.Time) int {
	conv := filepath.Dir(record)
	hash, err := os.Lstat(filepath.Dir(conv)) // #nosec G703 -- the record path the server set for this launch
	if err == nil && hash.IsDir() {
		rec, err := kirocli.ReadSessionRecord(context.Background(), conv)
		if err == nil && rec.ID.String() == filepath.Base(conv) {
			return 0
		}
	}
	if token == "" {
		return 1
	}
	body := fmt.Sprintf("pid=%d:time=%d:clear=1", pid, now.Unix())
	mac := sha256.Sum256([]byte(body + ":" + token))
	if _, err := fmt.Fprintf(w, "\033]7577;%s:mac=%x\033\\", body, mac); err != nil {
		return 1
	}
	return resumeCheckFresh
}
