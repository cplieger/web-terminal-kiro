package main

import (
	"sync/atomic"
	"testing"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// TestTabRestorer_ownerCanResume pins that a conversation goes to an entry that can resume
// it: a duplicate whose local record is gone opens fresh and leaves the id to the next one.
func TestTabRestorer_ownerCanResume(t *testing.T) {
	cloud := func(alias string) terminal.SessionSetEntry {
		return terminal.SessionSetEntry{Alias: alias, ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA)}}
	}
	local := func(alias string) terminal.SessionSetEntry {
		return terminal.SessionSetEntry{Alias: alias, ProgramResume: localRecord(resumeA)}
	}
	cases := []struct {
		name    string
		entries []terminal.SessionSetEntry
		want    []string // per entry: what plan builds, "" fresh, "skip" not restored
	}{
		{"the alias owner's local record is missing", []terminal.SessionSetEntry{local(resumeA), cloud("q2w3e4r5")}, []string{"", "cloud:" + resumeA}},
		{"the earliest entry's local record is missing", []terminal.SessionSetEntry{local("k3q7m2xa"), cloud("q2w3e4r5")}, []string{"", "cloud:" + resumeA}},
		{"the alias owner still wins among the eligible", []terminal.SessionSetEntry{local("k3q7m2xa"), cloud("q2w3e4r5"), cloud(resumeA)}, []string{"", "skip", "cloud:" + resumeA}},
		{"no entry can resume", []terminal.SessionSetEntry{local(resumeA), local("k3q7m2xa")}, []string{"", ""}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build, built := recordingBuilder()
			var pending atomic.Bool
			set := entrySet(tc.entries...)
			r := newTabRestorer(newSessionTitleSync(t.TempDir()), &set, build, &pending)
			for i, want := range tc.want {
				spec, ok := r.plan(t.Context(), i, r.set.Sessions[i])
				got := "skip"
				if ok {
					got = built(spec)
				}
				if got != want {
					t.Errorf("plan(%d) built %q, want %q", i, got, want)
				}
			}
		})
	}
}
