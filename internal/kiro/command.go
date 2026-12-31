package kiro

import (
	"os"
)

// sessionCommand builds the per-session PTY command: `kiro-cli chat` behind a sign-in
// guard that runs `kiro-cli login --use-device-flow` in the terminal first when `whoami`
// exits non-zero. The device flow is the only sign-in that works here: kiro-cli's
// default flow opens a browser on THIS host, a headless container. Only the final chat
// and resumeCheck get the tab's OSC7577_TOKEN. The script never interpolates cliPath or
// chatArgs ($0 and the positional params), so shell metacharacters cannot inject into
// it. Called once per SESSION, because cliPath is the manager's ACTIVE version directory.
func sessionCommand(cliPath string, chatArgs ...string) []string {
	const script = `if ! command -v "$0" >/dev/null 2>&1; then
printf '%s\n' 'kiro-cli is not installed or not on PATH. The first-boot install may have failed. Check the container logs and /healthz.'
exit 1
fi
if ! (unset OSC7577_TOKEN; exec "$0" whoami) >/dev/null 2>&1; then
printf '%s\n' 'kiro-cli is not signed in. Starting the device-flow sign-in.' 'Tap or click the URL it prints. Confirm the code there. The chat starts here on its own.' ''
(unset OSC7577_TOKEN; exec "$0" login --use-device-flow) || exit 1
fi
if [ -n "${WT_RESUME_RECORD-}" ]; then
"${WT_RESUME_CHECK-}" resume-check
case $? in
0) ;;
3)
printf '%s\n' 'The saved conversation is gone or damaged. Starting a new chat.'
skip='' opts=1
for a do
shift
if [ -n "$skip" ]; then skip=''; continue; fi
if [ "$a" = -- ]; then opts=''; fi
if [ -n "$opts" ] && [ "$a" = --resume-id ]; then skip=1; continue; fi
set -- "$@" "$a"
done
;;
*)
printf '%s\n' 'The saved conversation could not be checked. Close this tab and open a new one.'
exit 1
;;
esac
fi
unset WT_RESUME_RECORD WT_RESUME_CHECK
exec "$0" chat "$@"`
	return append([]string{"/bin/sh", "-c", script, cliPath}, chatArgs...)
}

// chatArgsAt is the index of the first chat arg in a sessionCommand argv.
const chatArgsAt = 4

// resumeRecordKey names the local record a restored tab resumes. sessionCommand drops the
// tab's --resume-id when, right before kiro-cli starts, resumeCheck finds the record no
// longer names the conversation: kiro-cli 3.8.0 resumes a remote session under an id it
// cannot read locally (tui.js Lgn), and no option forbids that.
const resumeRecordKey = "WT_RESUME_RECORD"

// programResumeTokenEnv is the variable the engine sets in each tab for OSC 7577 reports.
const programResumeTokenEnv = "OSC7577_TOKEN" // #nosec G101 -- a variable name, not a credential

// StripInheritedToken drops the token of the terminal this server was started in, so
// no helper it starts (a probe, an install, a tool) inherits it. The engine mints each tab's
// own.
func StripInheritedToken() {
	_ = os.Unsetenv(programResumeTokenEnv) // fails only on an invalid name
}
