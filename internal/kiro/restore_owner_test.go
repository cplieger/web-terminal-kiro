package kiro

import (
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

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
				spec, ok := r.plan(t.Context(), i, &r.set.Sessions[i])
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
				spec, ok := r.plan(t.Context(), i, &r.set.Sessions[i])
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

// TestTabRestorer_expiringOwnerLeavesTheConversation pins that a duplicate whose record has
// an end never takes the conversation from an entry that can resume it: once its record
// ends, before readiness or between the plans, the other entry still resumes it.
func TestTabRestorer_expiringOwnerLeavesTheConversation(t *testing.T) {
	cloud := func(alias string, expires time.Time) terminal.SessionSetEntry {
		return terminal.SessionSetEntry{Alias: alias, ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA), Expires: expires}}
	}

	t.Run("it expires while the restore waits for readiness", func(t *testing.T) {
		deps := newTestDeps(true)
		deps.cmd = staticCmd("/bin/sh", "-c", "exec cat", "sh")
		build := newSessionBuilder(deps)
		mgr := terminal.NewSessionManager(build(nil))
		t.Cleanup(func() { shutdownManager(t, mgr) })
		deadline := time.Now().Add(300 * time.Millisecond)
		set := entrySet(cloud("k3q7m2xa", time.Time{}), cloud(resumeA, deadline))
		var pending atomic.Bool
		r := newTabRestorer(newSessionTitleSync(t.TempDir()), "/work", &set, build, &pending)
		r.Run(t.Context(), mgr, func() bool { return time.Now().After(deadline) })
		var holders []string
		for _, e := range mgr.CaptureSessionSet(nil).Sessions {
			if e.ProgramResume != nil {
				holders = append(holders, e.Alias)
			}
		}
		if !slices.Equal(holders, []string{resumeA}) {
			t.Errorf("tabs holding the conversation, by address: %q; want one, under %s", holders, resumeA)
		}
	})

	t.Run("it expires between the plans", func(t *testing.T) {
		build, built := recordingBuilder()
		set := entrySet(cloud("k3q7m2xa", time.Time{}), cloud(resumeA, time.Now().Add(time.Hour)))
		var pending atomic.Bool
		r := newTabRestorer(newSessionTitleSync(t.TempDir()), "/work", &set, build, &pending)
		spec, ok := r.plan(t.Context(), 0, &set.Sessions[0])
		if ok {
			if got := built(spec); got != "cloud:"+resumeA || spec.Alias != resumeA {
				t.Errorf("plan(0) built %q under %q, want cloud:%s under its id", got, spec.Alias, resumeA)
			}
		} else {
			t.Errorf("plan(0) skipped the entry; want it to resume cloud:%s", resumeA)
		}
		ended := set.Sessions[1]
		ended.ProgramResume = nil
		if spec, ok := r.plan(t.Context(), 1, &ended); !ok || built(spec) != "" {
			t.Errorf("plan(1) of the ended record = %v; want a fresh chat", ok)
		}
	})
}

// TestTabRestorer_recordEndingInThePlan pins that a record ending after the engine's own
// expiry check is treated as the engine treats an ended one: an exited entry, kept only for
// its record, is not restored, and any other entry opens fresh.
func TestTabRestorer_recordEndingInThePlan(t *testing.T) {
	for _, tc := range []struct {
		name   string
		exited bool
		want   string // what plan builds, "" fresh, "skip" not restored
	}{
		{"an exited entry is not restored", true, "skip"},
		{"a running entry opens fresh", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build, built := recordingBuilder()
			e := terminal.SessionSetEntry{Alias: resumeA, Exited: tc.exited, ProgramResume: &terminal.ProgramResume{Argv: kiroCloudArgv(resumeA), Expires: time.Now().Add(-time.Millisecond)}}
			set := entrySet(e)
			var pending atomic.Bool
			r := newTabRestorer(newSessionTitleSync(t.TempDir()), "/work", &set, build, &pending)
			spec, ok := r.plan(t.Context(), 0, &e)
			got := "skip"
			if ok {
				got = built(spec)
			}
			if got != tc.want {
				t.Errorf("plan built %q, want %q", got, tc.want)
			}
		})
	}
}
