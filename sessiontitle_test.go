package main

import (
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/go/kirocli"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// fakeSetter is the session manager as the syncer sees it: a live tab set, each tab's OSC
// 7577 record, the client title rung and the URL alias.
type fakeSetter struct {
	// records is each tab's record as the engine would list it; a tab absent from it has none.
	records map[terminal.SessionID]*terminal.ProgramResume
	missing map[terminal.SessionID]bool
	// aliases is each tab's URL alias as the engine would hold it.
	aliases map[terminal.SessionID]string
	// calls and aliasCalls are "id=value" in call order, so a repeat push is visible.
	calls      []string
	aliasCalls []string
	live       []terminal.SessionID
}

func (f *fakeSetter) SetSessionTitle(id terminal.SessionID, title string) bool {
	f.calls = append(f.calls, string(id)+"="+title)
	return !f.missing[id]
}

// SetSessionAlias refuses an alias another live tab holds, as the engine does.
func (f *fakeSetter) SetSessionAlias(id terminal.SessionID, alias string) bool {
	f.aliasCalls = append(f.aliasCalls, string(id)+"="+alias)
	if f.missing[id] {
		return false
	}
	for other, held := range f.aliases {
		if other != id && held == alias && slices.Contains(f.live, other) {
			return false
		}
	}
	if f.aliases == nil {
		f.aliases = make(map[terminal.SessionID]string)
	}
	f.aliases[id] = alias
	return true
}

// ResetSessionAlias stands in for the engine's fresh minted alias with "minted".
func (f *fakeSetter) ResetSessionAlias(id terminal.SessionID) bool {
	f.aliasCalls = append(f.aliasCalls, string(id)+"=<reset>")
	if f.missing[id] {
		return false
	}
	if f.aliases == nil {
		f.aliases = make(map[terminal.SessionID]string)
	}
	f.aliases[id] = "minted"
	return true
}

func (f *fakeSetter) List() []terminal.SessionInfo {
	out := make([]terminal.SessionInfo, 0, len(f.live))
	for _, id := range f.live {
		out = append(out, terminal.SessionInfo{ID: id, Alias: f.aliases[id], ProgramResume: f.records[id]})
	}
	return out
}

// titleFixture is a syncer over a temp HOME plus the two inputs production gives it: each
// tab's OSC 7577 record and kiro-cli's session records.
type titleFixture struct {
	t       *testing.T
	sync    *sessionTitleSync
	records map[terminal.SessionID]*terminal.ProgramResume
	home    string
}

func newTitleFixture(t *testing.T) *titleFixture {
	t.Helper()
	home := t.TempDir()
	return &titleFixture{
		t: t, sync: newSessionTitleSync(home), home: home,
		records: make(map[terminal.SessionID]*terminal.ProgramResume),
	}
}

// setter is a manager listing live, sharing the fixture's records.
func (f *titleFixture) setter(live ...terminal.SessionID) *fakeSetter {
	return &fakeSetter{live: live, records: f.records}
}

// kiroLocalArgv is what kiro-cli reports for a local conversation (tui.js TPr plus the id).
func kiroLocalArgv(kiroID string) []string {
	return []string{"kiro-cli", "chat", "--agent-engine=v3", "--resume-id", kiroID}
}

// kiroCloudArgv is what kiro-cli reports for a remote conversation (tui.js RPr plus the id).
func kiroCloudArgv(kiroID string) []string {
	return []string{"kiro-cli", "chat", "--agent-engine=v3", "--cloud", "--resume-id", kiroID}
}

// mapping is kiro-cli in tabID reporting the local conversation kiroID.
func (f *titleFixture) mapping(tabID terminal.SessionID, kiroID string) {
	f.records[tabID] = &terminal.ProgramResume{Argv: kiroLocalArgv(kiroID), Cwd: "/work"}
}

// session plants a kiro session record under a per-workspace hash directory, the level the
// syncer scans because the hash is kiro's private business.
func (f *titleFixture) session(hash, kiroID, body string) {
	f.t.Helper()
	dir := filepath.Join(f.home, ".kiro", "sessions", hash, kiroID)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		f.t.Fatalf("mkdir session %s: %v", kiroID, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session.json"), []byte(body), 0o600); err != nil {
		f.t.Fatalf("write session.json %s: %v", kiroID, err)
	}
}

// titleJSON is a session.json for the conversation kiroID with the given title.
func titleJSON(kiroID, title string) string {
	return `{"id":` + quote(kiroID) + `,"title":` + quote(title) + `,"status":"in_progress"}`
}

func quote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

const (
	titleThreadA = "sess_11111111-2222-3333-4444-555555555555"
	titleThreadB = "sess_99999999-8888-7777-6666-555555555555"
	titleThreadC = "sess_44444444-3333-2222-1111-000000000000"
)

func TestSessionTitlePushesKiroTitle(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "Kopia audit: landed, verified, cleaned"))

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)

	want := "tab1=Kopia audit: landed, verified, cleaned"
	if len(set.calls) != 1 || set.calls[0] != want {
		t.Errorf("pushed %v, want exactly [%q]", set.calls, want)
	}
}

// The poller runs every few seconds for the life of a tab, and a title changes a handful of
// times per conversation, so an unchanged title must not call into the manager again.
func TestSessionTitlePushesOnlyOnChange(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "first message verbatim"))

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)
	f.sync.pass(t.Context(), set)
	if len(set.calls) != 1 {
		t.Fatalf("pushed %v, want one push for an unchanged title", set.calls)
	}

	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "Fixing flaky CI checks"))
	f.sync.pass(t.Context(), set)
	if len(set.calls) != 2 || set.calls[1] != "tab1=Fixing flaky CI checks" {
		t.Errorf("pushed %v, want the updated title as a second push", set.calls)
	}
}

func TestSessionTitleSkipsUnusableTitles(t *testing.T) {
	cases := map[string]string{
		"kiro placeholder":          titleJSON(titleThreadA, placeholderTitle),
		"empty title":               titleJSON(titleThreadA, ""),
		"whitespace only":           titleJSON(titleThreadA, "   "),
		"title key absent":          `{"id":"` + titleThreadA + `","status":"in_progress"}`,
		"another conversation's":    titleJSON(titleThreadB, "conversation B"),
		"an id key in another case": `{"ID":"` + titleThreadA + `","title":"conversation A"}`,
		"not json at all":           `this is not json`,
		"truncated json":            `{`,
		"over the bound":            `{"id":"` + titleThreadA + `","title":"` + strings.Repeat("a", kirocli.MaxSessionRecordBytes) + `"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			f := newTitleFixture(t)
			f.mapping("tab1", titleThreadA)
			f.session("hash0", titleThreadA, body)

			set := f.setter("tab1")
			f.sync.pass(t.Context(), set)
			if len(set.calls) != 0 {
				t.Errorf("pushed %v, want nothing pushed", set.calls)
			}
			if got := f.sync.mappedSessions()["tab1"]; got != titleThreadA {
				t.Errorf("mapped %q, want %q: the record names the conversation whatever its title", got, titleThreadA)
			}
		})
	}
}

// Only kiro-cli's two chat shapes name a conversation; the record is the engine's, so any
// program in the tab could have reported it.
func TestSessionTitleMapsOnlyAKiroConversation(t *testing.T) {
	cases := map[string]*terminal.ProgramResume{
		"no record":      nil,
		"another tool":   {Argv: []string{"nvim", "-S", "/tmp/s.vim"}},
		"project resume": {Argv: []string{"kiro-cli", "kmux", "--resume-id", titleThreadA}},
		"extra argument": {Argv: append(kiroLocalArgv(titleThreadA), "--trust-all-tools")},
		"malformed id":   {Argv: kiroLocalArgv("sess_../../etc")},
	}
	for name, rec := range cases {
		t.Run(name, func(t *testing.T) {
			f := newTitleFixture(t)
			f.session("hash0", titleThreadA, titleJSON(titleThreadA, "not this tab's"))
			f.records["tab1"] = rec

			set := f.setter("tab1")
			f.sync.pass(t.Context(), set)
			if len(set.calls) != 0 || len(set.aliasCalls) != 0 {
				t.Errorf("pushed %v and aliased %v, want neither", set.calls, set.aliasCalls)
			}
			if got := f.sync.mappedSessions(); len(got) != 0 {
				t.Errorf("mappedSessions() = %v, want none", got)
			}
		})
	}
}

// A remote conversation has no local record or workflow run: the tab is aliased, joins no
// local session and keeps the automatic name.
func TestSessionTitleAliasesACloudConversationWithoutATitle(t *testing.T) {
	f := newTitleFixture(t)
	f.records["tab1"] = &terminal.ProgramResume{Argv: kiroCloudArgv(titleThreadA)}

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)
	if len(set.calls) != 0 {
		t.Errorf("pushed %v, want no title", set.calls)
	}
	if got, ok := f.sync.mappedSessions()["tab1"]; ok {
		t.Errorf("mapped %q, want no local session", got)
	}
	if got := set.aliases["tab1"]; got != titleThreadA {
		t.Errorf("alias = %q, want %q", got, titleThreadA)
	}
}

func TestSessionTitleScansEveryWorkspaceHashDir(t *testing.T) {
	f := newTitleFixture(t)
	id := "sess_abcdef01-2345-6789-abcd-ef0123456789"
	f.mapping("tab1", id)
	other := "sess_00000000-0000-0000-0000-000000000000"
	f.session("hash0", other, titleJSON(other, "another workspace"))
	if err := os.MkdirAll(filepath.Join(f.home, ".kiro", "sessions", "hash1"), 0o750); err != nil {
		t.Fatalf("mkdir a hash directory with no sessions in it: %v", err)
	}
	f.session("hash2", id, titleJSON(id, "Kopia audit: landed, verified, cleaned"))

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)

	want := "tab1=Kopia audit: landed, verified, cleaned"
	if len(set.calls) != 1 || set.calls[0] != want {
		t.Errorf("pushed %v, want exactly [%q]: the scan must carry on past a hash directory that does not hold this session", set.calls, want)
	}
}

// kirocli.SessionDirs reports a linked bucket rather than skip it, so no record is trusted
// while one is in the store, a real bucket's included.
func TestSessionTitleTakesNoTitleBesideALinkedBucket(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "conversation A"))
	if err := os.Symlink(t.TempDir(), filepath.Join(f.home, ".kiro", "sessions", "hashL")); err != nil {
		t.Fatal(err)
	}

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)
	if len(set.calls) != 0 {
		t.Errorf("pushed %v, want no title while a bucket is a link", set.calls)
	}
}

func TestSessionTitleTakesNoTitleFromALinkedSessionDir(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	target := filepath.Join(t.TempDir(), titleThreadA)
	if err := os.MkdirAll(target, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, kirocli.SessionRecordName), []byte(titleJSON(titleThreadA, "conversation A")), 0o600); err != nil {
		t.Fatal(err)
	}
	bucket := filepath.Join(f.home, ".kiro", "sessions", "hash0")
	if err := os.MkdirAll(bucket, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(bucket, titleThreadA)); err != nil {
		t.Fatal(err)
	}

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)
	if len(set.calls) != 0 {
		t.Errorf("pushed %v, want no title through a linked session directory", set.calls)
	}
}

// A session.json naming another id is another conversation's record, wherever it sorts.
func TestSessionTitleSkipsAnotherConversationsRecord(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadB, "conversation B"))
	f.session("hash1", titleThreadA, titleJSON(titleThreadA, "conversation A"))

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)
	if want := "tab1=conversation A"; len(set.calls) != 1 || set.calls[0] != want {
		t.Errorf("pushed %v, want exactly [%q]", set.calls, want)
	}
}

// The engine's rung drops only C0 and DEL, so bidi, C1 and line controls are the syncer's.
func TestSessionTitleSanitizesUntrustedTitle(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, `{"id":"`+titleThreadA+`","title":"alpha\u202ebeta\nline\u0085tail"}`)

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)

	const want = "tab1=alpha beta line tail"
	if len(set.calls) != 1 || set.calls[0] != want {
		t.Errorf("pushed %q, want [%q]", set.calls, want)
	}
}

// /chat in a tab re-points its record to another conversation. The engine keeps a client
// title until something replaces it, so a new conversation with no title yet must clear the
// old one's.
func TestSessionTitleClearsTheRungWhenTheTabIsRepointed(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "the first conversation"))

	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)
	if want := "tab1=the first conversation"; len(set.calls) != 1 || set.calls[0] != want {
		t.Fatalf("first pass pushed %v, want [%q]", set.calls, want)
	}

	f.mapping("tab1", titleThreadB)
	f.session("hash0", titleThreadB, titleJSON(titleThreadB, placeholderTitle))
	f.sync.pass(t.Context(), set)
	if want := "tab1="; len(set.calls) != 2 || set.calls[1] != want {
		t.Fatalf("after the re-point pushed %v, want a clearing %q", set.calls, want)
	}

	f.session("hash0", titleThreadB, titleJSON(titleThreadB, "the second conversation"))
	f.sync.pass(t.Context(), set)
	if want := "tab1=the second conversation"; len(set.calls) != 3 || set.calls[2] != want {
		t.Errorf("after the new session gained a title pushed %v, want %q", set.calls, want)
	}
}

// A new conversation that already has a title replaces the old one in one push, and the memo
// follows the conversation even when the two titles are the same text.
func TestSessionTitleRepointWithATitleReplacesWithoutClearing(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "the first conversation"))
	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)

	f.mapping("tab1", titleThreadB)
	f.session("hash0", titleThreadB, titleJSON(titleThreadB, "the second conversation"))
	f.sync.pass(t.Context(), set)
	if want := []string{"tab1=the first conversation", "tab1=the second conversation"}; !slices.Equal(set.calls, want) {
		t.Fatalf("pushed %v, want %v", set.calls, want)
	}

	f.mapping("tab1", titleThreadC)
	f.session("hash0", titleThreadC, titleJSON(titleThreadC, "the second conversation"))
	f.sync.pass(t.Context(), set)
	if len(set.calls) != 3 || set.calls[2] != "tab1=the second conversation" {
		t.Errorf("pushed %v, want a third push: a re-point is a change even when the title text is unchanged", set.calls)
	}

	// The memo now names titleThreadC: renaming titleThreadB must not reach the tab.
	f.session("hash0", titleThreadB, titleJSON(titleThreadB, "renamed elsewhere"))
	f.sync.pass(t.Context(), set)
	if len(set.calls) != 3 {
		t.Errorf("pushed %v, want no push for a conversation the tab left", set.calls)
	}
}

// A clear, or a record in another shape, means the tab holds no conversation: its title from
// the last one goes, and so does its mapping.
func TestSessionTitleUnmappedTabLosesItsTitle(t *testing.T) {
	for name, rec := range map[string]*terminal.ProgramResume{
		"clear":         nil,
		"another shape": {Argv: []string{"bash"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTitleFixture(t)
			f.mapping("tab1", titleThreadA)
			f.session("hash0", titleThreadA, titleJSON(titleThreadA, "a conversation"))
			set := f.setter("tab1")
			f.sync.pass(t.Context(), set)

			f.records["tab1"] = rec
			f.sync.pass(t.Context(), set)
			f.sync.pass(t.Context(), set)

			if want := []string{"tab1=a conversation", "tab1="}; !slices.Equal(set.calls, want) {
				t.Errorf("pushed %v, want %v: one clear, then nothing", set.calls, want)
			}
			if got := f.sync.mappedSessions(); len(got) != 0 {
				t.Errorf("mappedSessions() = %v, want none", got)
			}

			// The same conversation reported again is pushed again.
			f.mapping("tab1", titleThreadA)
			f.sync.pass(t.Context(), set)
			if len(set.calls) != 3 || set.calls[2] != "tab1=a conversation" {
				t.Errorf("pushed %v, want the title again once the tab reports it", set.calls)
			}
		})
	}
}

// A local and a cloud conversation can share an id: the local record's title and workflow
// runs are not the cloud conversation's.
func TestSessionTitleSameIDSourceSwitch(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "the local conversation"))
	raw, err := os.ReadFile(filepath.Join("testdata", "workflow-state", "running.json"))
	if err != nil {
		t.Fatalf("read the running fixture: %v", err)
	}
	run := filepath.Join(f.home, ".kiro", "sessions", "hash0", kirocli.WorkflowsDirName, "wf_1111")
	if err := os.MkdirAll(run, 0o750); err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(string(raw), workflowFixtureParent, titleThreadA)
	if err := os.WriteFile(filepath.Join(run, kirocli.RunStateName), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	watch := newWorkflowWatch(f.home, f.sync.mappedSessions)
	set := f.setter("tab1")
	working := workflowMark{State: workflowMarkWorking, Tally: workflowTally{Total: 1, Working: 1}}

	f.sync.pass(t.Context(), set)
	watch.pass(t.Context(), set)
	if got := watch.mark("tab1"); got != working {
		t.Fatalf("local tab mark = %+v, want %+v", got, working)
	}

	f.records["tab1"] = &terminal.ProgramResume{Argv: kiroCloudArgv(titleThreadA)}
	f.sync.pass(t.Context(), set)
	watch.pass(t.Context(), set)
	if want := []string{"tab1=the local conversation", "tab1="}; !slices.Equal(set.calls, want) {
		t.Errorf("pushed %v, want %v: the cloud conversation has no local title", set.calls, want)
	}
	if got, ok := f.sync.mappedSessions()["tab1"]; ok {
		t.Errorf("cloud tab joined to local session %q", got)
	}
	if got := watch.mark("tab1"); got != (workflowMark{}) {
		t.Errorf("cloud tab mark = %+v, want none from a local run", got)
	}
	if got := set.aliases["tab1"]; got != titleThreadA {
		t.Errorf("alias = %q, want %q", got, titleThreadA)
	}

	f.mapping("tab1", titleThreadA)
	f.sync.pass(t.Context(), set)
	watch.pass(t.Context(), set)
	if len(set.calls) != 3 || set.calls[2] != "tab1=the local conversation" {
		t.Errorf("pushed %v, want the local title again", set.calls)
	}
	if got := watch.mark("tab1"); got != working {
		t.Errorf("local tab mark = %+v after switching back, want %+v", got, working)
	}
}

// A tab that closed between the sweep's snapshot and its push returns false from the
// manager; nothing about it may be kept.
func TestSessionTitleForgetsATabThatClosedMidSweep(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("gonetab", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "a real title"))

	set := f.setter("gonetab")
	set.missing = map[terminal.SessionID]bool{"gonetab": true}
	f.sync.pass(t.Context(), set)

	if _, ok := f.sync.pushed["gonetab"]; ok {
		t.Error("pushed still holds a tab the manager refused")
	}
}

// A closed tab's title is frozen, so only the manager's list can say it is gone; a recycled
// memo would judge a later tab's title unchanged.
func TestSessionTitleForgetsAClosedTab(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("closedtab", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "a real title"))
	set := f.setter("closedtab")
	f.sync.pass(t.Context(), set)
	if len(set.calls) != 1 {
		t.Fatalf("first pass pushed %v, want exactly one push before the tab closes", set.calls)
	}

	set.live = nil
	f.sync.pass(t.Context(), set)

	if len(set.calls) != 1 {
		t.Errorf("pushed %v after the tab left the manager's list, want no second push", set.calls)
	}
	if _, ok := f.sync.pushed["closedtab"]; ok {
		t.Error("pushed still holds the closed tab")
	}
	if _, ok := f.sync.aliasRefused["closedtab"]; ok {
		t.Error("aliasRefused still holds the closed tab")
	}
	if got := f.sync.mappedSessions(); len(got) != 0 {
		t.Errorf("mappedSessions() = %v after the tab closed, want none", got)
	}
}

// capturedLog swaps the process-global default logger for a Debug-level handler writing into
// a buffer, restores it when the test ends, and returns the buffer. No test using it may be
// parallel.
func capturedLog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	capture.SwapDefault(t, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	return &buf
}

// Serial: capturedLog swaps the process-global logger.
func TestSessionTitleNoMappingRecord(t *testing.T) {
	const record = "no live tab names a kiro-cli conversation"

	t.Run("a live tab with no record is reported", func(t *testing.T) {
		f := newTitleFixture(t)
		logged := capturedLog(t)
		f.sync.pass(t.Context(), f.setter("tab1"))
		if out := logged.String(); !strings.Contains(out, record) {
			t.Errorf("logged %q, want a record naming %q", out, record)
		}
	})

	t.Run("no live tab is silent", func(t *testing.T) {
		f := newTitleFixture(t)
		logged := capturedLog(t)
		f.sync.pass(t.Context(), f.setter())
		if out := logged.String(); strings.Contains(out, record) {
			t.Errorf("logged %q, want no record naming %q", out, record)
		}
	})

	t.Run("a mapped tab is silent", func(t *testing.T) {
		f := newTitleFixture(t)
		f.mapping("tab1", titleThreadA)
		logged := capturedLog(t)
		f.sync.pass(t.Context(), f.setter("tab1"))
		if out := logged.String(); strings.Contains(out, record) {
			t.Errorf("logged %q, want no record naming %q", out, record)
		}
	})
}

// A blank or relative HOME gives a relative store path, which no lookup trusts; this record
// is the only thing that says why.
func TestNewSessionTitleSyncWarnsOnlyOnANonAbsoluteHome(t *testing.T) {
	const record = "HOME is not an absolute path"

	for name, home := range map[string]string{"a blank home": "", "a relative home": "config/home"} {
		t.Run(name+" says why no title will resolve", func(t *testing.T) {
			logged := capturedLog(t)
			newSessionTitleSync(home)
			if out := logged.String(); !strings.Contains(out, record) {
				t.Errorf("logged %q, want a record naming %q", out, record)
			}
		})
	}

	t.Run("a real home is silent", func(t *testing.T) {
		logged := capturedLog(t)
		newSessionTitleSync(t.TempDir())
		if out := logged.String(); strings.Contains(out, record) {
			t.Errorf("logged %q, want silence", out)
		}
	})
}

// The workflow watcher joins through mappedSessions, which is written at mapping time: a
// mapped tab whose record has no usable title is still published.
func TestSessionTitlePublishesTheMappingItResolved(t *testing.T) {
	t.Run("one entry per live tab holding a local conversation", func(t *testing.T) {
		f := newTitleFixture(t)
		f.mapping("tab1", titleThreadA)
		f.mapping("tab2", titleThreadB)
		f.records["tab3"] = &terminal.ProgramResume{Argv: kiroCloudArgv(titleThreadC)}
		f.session("hash0", titleThreadA, titleJSON(titleThreadA, placeholderTitle))

		f.sync.pass(t.Context(), f.setter("tab1", "tab2", "tab3", "tab4"))

		want := map[terminal.SessionID]string{"tab1": titleThreadA, "tab2": titleThreadB}
		if got := f.sync.mappedSessions(); !maps.Equal(got, want) {
			t.Errorf("mappedSessions() = %v, want %v", got, want)
		}
	})

	t.Run("nothing is published before the first sweep", func(t *testing.T) {
		f := newTitleFixture(t)
		if got := f.sync.mappedSessions(); got != nil {
			t.Errorf("mappedSessions() = %v before any sweep, want nil", got)
		}
	})
}
