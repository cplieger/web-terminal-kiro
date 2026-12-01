package main

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// osc7577Send is a shell snippet writing one OSC 7577 report with body fields (each
// "key=value", already encoded), built as the protocol's own shell wrapper builds one: the
// shell's pid, `date +%s`, and the mac from $OSC7577_TOKEN through sha256sum.
// https://www.superlogical.com/rex/docs/build/program-resume
func osc7577Send(fields string) string {
	return `body="pid=$$:time=$(date +%s):` + fields + `"; ` +
		`mac=$(printf '%s:%s' "$body" "$OSC7577_TOKEN" | sha256sum | cut -c1-64); ` +
		`printf '\033]7577;%s:mac=%s\033\\' "$body" "$mac"; `
}

// osc7577Argv is the argv field for argv, each element standard base64.
func osc7577Argv(argv ...string) string {
	enc := make([]string, len(argv))
	for i, a := range argv {
		enc[i] = base64.StdEncoding.EncodeToString([]byte(a))
	}
	return "argv=" + strings.Join(enc, ",")
}

// osc7577Report is a snippet reporting argv as the resume command.
func osc7577Report(argv ...string) string { return osc7577Send(osc7577Argv(argv...)) }

// osc7577Clear is a snippet clearing the shell's record.
func osc7577Clear() string { return osc7577Send("clear=1") }

// osc7577WrongMac is a snippet reporting argv with a mac computed over another token.
func osc7577WrongMac(argv ...string) string {
	return `body="pid=$$:time=$(date +%s):` + osc7577Argv(argv...) + `"; ` +
		`mac=$(printf '%s:%s' "$body" "not-the-token" | sha256sum | cut -c1-64); ` +
		`printf '\033]7577;%s:mac=%s\033\\' "$body" "$mac"; `
}

// listedRecord is one listed session's OSC 7577 record, nil when it holds none.
func listedRecord(t *testing.T, mgr *terminal.SessionManager, id terminal.SessionID) *terminal.ProgramResume {
	t.Helper()
	for _, s := range mgr.List() {
		if s.ID == id {
			return s.ProgramResume
		}
	}
	t.Fatalf("session %s is not listed", terminal.LogID(id))
	return nil
}

// waitRecord polls the list until ok accepts the session's record, failing at the deadline
// with the last record seen.
func waitRecord(t *testing.T, mgr *terminal.SessionManager, id terminal.SessionID, why string, ok func(*terminal.ProgramResume) bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := listedRecord(t, mgr, id)
		if ok(got) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("session record = %+v at the deadline: %s", got, why)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
