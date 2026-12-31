package kiro

import (
	"os"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// Restored is what the restorer decided for one tab: the kiro-cli conversation it
// resumes, with the saved OSC 7577 record it was decided from, or with conv nil a fresh chat.
// record is a local conversation's session.json, which sessionCommand requires at launch.
type Restored struct {
	conv   *kiroResume
	record string
	rec    terminal.ProgramResume
}

// env is env plus what sessionCommand's record check needs: a local resume's record and this
// binary, else empty, so a value the server inherited never reaches a launch. A binary
// os.Executable cannot name stays empty, which ends the launch.
func (r *Restored) env(env []string) []string {
	record, check := "", ""
	if r != nil && r.conv != nil && !r.conv.cloud {
		record = r.record
		check, _ = os.Executable()
	}
	return append(env, resumeRecordKey+"="+record, resumeCheckKey+"="+check)
}

// Argv is cmd, an Install.Command, as the tab comes back with it.
func (r *Restored) Argv(cmd []string) []string {
	switch {
	case r == nil:
		return cmd
	case r.conv == nil:
		return freshArgv(cmd)
	}
	return r.conv.argv(cmd)
}

// Resumes reports whether the tab goes on with a conversation.
func (r *Restored) Resumes() bool { return r != nil && r.conv != nil }

// Options are how a terminal runs kiro-cli as r, with env added to its environment.
func (r *Restored) Options(env []string) []terminal.Option {
	o := []terminal.Option{
		terminal.WithEnv(r.env(env)),
		// kiro-cli says over OSC 7577 which conversation it has. Only that is read, and the
		// command it names is never run.
		terminal.WithProgramResume(true),
		// A flag can hold a token.
		terminal.WithCommandLogValue("[redacted]"),
	}
	if r.Resumes() {
		// Held from the first moment, so that a save before kiro-cli reports, as at its
		// sign-in, keeps the conversation.
		o = append(o, terminal.WithRestoredProgram(r.rec))
	}
	return o
}
