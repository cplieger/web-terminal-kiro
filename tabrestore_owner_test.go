package main

import (
	"os"
	"path/filepath"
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
			r := newTabRestorer(newSessionTitleSync(t.TempDir()), "/work", &set, build, &pending)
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

// TestTabRestorer_recordOutsideWorkDir pins that a record whose directory is gone or is not
// the work directory opens fresh, and that it leaves its conversation to a duplicate that
// can resume it.
func TestTabRestorer_recordOutsideWorkDir(t *testing.T) {
	workDir := t.TempDir()
	other := t.TempDir()
	link := filepath.Join(t.TempDir(), "work")
	if err := os.Symlink(workDir, link); err != nil {
		t.Fatal(err)
	}
	at := func(alias, cwd string) terminal.SessionSetEntry {
		return terminal.SessionSetEntry{Alias: alias, ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA), Cwd: cwd}}
	}
	cases := []struct {
		name    string
		entries []terminal.SessionSetEntry
		want    []string // per entry: what plan builds, "" fresh, "skip" not restored
	}{
		{"a deleted directory leaves the id to a duplicate", []terminal.SessionSetEntry{at(resumeA, filepath.Join(workDir, "gone")), at("k3q7m2xa", workDir)}, []string{"", "cloud:" + resumeA}},
		{"another directory leaves the id to a duplicate", []terminal.SessionSetEntry{at(resumeA, other), at("k3q7m2xa", "")}, []string{"", "cloud:" + resumeA}},
		{"a deleted directory alone opens fresh", []terminal.SessionSetEntry{at(resumeA, "/nonexistent-osc7577")}, []string{""}},
		{"the work directory resumes", []terminal.SessionSetEntry{at(resumeA, workDir+"/")}, []string{"cloud:" + resumeA}},
		{"a link to the work directory resumes", []terminal.SessionSetEntry{at(resumeA, link)}, []string{"cloud:" + resumeA}},
		{"no directory resumes", []terminal.SessionSetEntry{at(resumeA, "")}, []string{"cloud:" + resumeA}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			build, built := recordingBuilder()
			var pending atomic.Bool
			set := entrySet(tc.entries...)
			r := newTabRestorer(newSessionTitleSync(t.TempDir()), workDir, &set, build, &pending)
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
