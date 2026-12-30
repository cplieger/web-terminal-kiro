package main

import (
	"slices"
	"testing"

	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

const (
	aliasThreadA = "sess_11111111-2222-3333-4444-555555555555"
	aliasThreadB = "sess_aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
)

func TestSessionAliasFollowsTheMappedThread(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", aliasThreadA)
	set := f.setter("tab1")

	f.sync.pass(t.Context(), set)
	if got := set.aliases["tab1"]; got != aliasThreadA {
		t.Fatalf("alias after the first pass = %q, want the mapped thread %q", got, aliasThreadA)
	}

	f.sync.pass(t.Context(), set)
	if len(set.aliasCalls) != 1 {
		t.Errorf("SetSessionAlias calls = %v, want one for an unchanged mapping", set.aliasCalls)
	}

	// /chat inside the tab re-points its mapping to another thread.
	f.mapping("tab1", aliasThreadB)
	f.sync.pass(t.Context(), set)
	if got := set.aliases["tab1"]; got != aliasThreadB {
		t.Errorf("alias after a repoint = %q, want %q", got, aliasThreadB)
	}
}

// Serial: capture.Default swaps the process-global logger.
func TestSessionAliasRefusalIsLoggedOnceAndRetried(t *testing.T) {
	records := capture.Default(t)
	f := newTitleFixture(t)
	f.mapping("tab1", aliasThreadA)
	f.mapping("tab2", aliasThreadA)
	set := f.setter("tab1", "tab2")
	set.aliases = map[terminal.SessionID]string{"tab1": aliasThreadA}

	f.sync.pass(t.Context(), set)
	f.sync.pass(t.Context(), set)
	const refusal = "URL alias not applied"
	if n := records.Count(refusal); n != 1 {
		t.Errorf("refusal logged %d times over two passes, want once; log = %q", n, records.Messages())
	}
	if !slices.Contains(set.aliasCalls, "tab2="+aliasThreadA) {
		t.Fatalf("SetSessionAlias calls = %v, want tab2 asked for the thread", set.aliasCalls)
	}
	if got := set.aliases["tab2"]; got != "" {
		t.Fatalf("tab2 alias = %q while tab1 holds the thread, want none", got)
	}

	// The holder closes; the next pass hands the thread to tab2.
	set.live = []terminal.SessionID{"tab2"}
	f.sync.pass(t.Context(), set)
	if got := set.aliases["tab2"]; got != aliasThreadA {
		t.Errorf("tab2 alias after the holder closed = %q, want %q", got, aliasThreadA)
	}
}

func TestSessionAliasIsNeverSetForAClosedTab(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("closedtab", aliasThreadA)
	set := f.setter()

	f.sync.pass(t.Context(), set)
	if len(set.aliasCalls) != 0 {
		t.Errorf("SetSessionAlias calls = %v for a tab the manager does not list, want none", set.aliasCalls)
	}
}

func TestSessionAliasForgetsAClosedTabsRefusal(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", aliasThreadA)
	f.mapping("tab2", aliasThreadA)
	set := f.setter("tab1", "tab2")
	set.aliases = map[terminal.SessionID]string{"tab1": aliasThreadA}
	f.sync.pass(t.Context(), set)
	if _, ok := f.sync.aliasRefused["tab2"]; !ok {
		t.Fatal("tab2's refusal was not recorded")
	}

	set.live = []terminal.SessionID{"tab1"}
	f.sync.pass(t.Context(), set)
	if _, ok := f.sync.aliasRefused["tab2"]; ok {
		t.Error("aliasRefused still holds a closed tab, want it pruned to the live set")
	}
}

func TestSessionAliasReachesTheLiveManager(t *testing.T) {
	deps := newTestDeps(true)
	deps.cmd = staticCmd("/bin/sh", "-c", osc7577Report(kiroLocalArgv(aliasThreadA)...)+"exec cat")
	_, mgr, _, tab := mustStartSession(t, deps)
	waitRecord(t, mgr, tab, "the child's report was never accepted", func(r *terminal.ProgramResume) bool { return r != nil })

	newTitleFixture(t).sync.pass(t.Context(), mgr)

	list := mgr.List()
	for i := range list {
		if list[i].ID == tab {
			if list[i].Alias != aliasThreadA {
				t.Errorf("List() alias for the tab = %q, want %q", list[i].Alias, aliasThreadA)
			}
			return
		}
	}
	t.Fatalf("List() does not carry the started tab; got %d sessions", len(list))
}

func TestSessionAliasIsDroppedWithTheConversation(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", aliasThreadA)
	f.mapping("tab2", aliasThreadA)
	set := f.setter("tab1", "tab2")
	f.sync.pass(t.Context(), set)
	if got := set.aliases["tab1"]; got != aliasThreadA {
		t.Fatalf("tab1 alias = %q, want %q", got, aliasThreadA)
	}

	// tab1 clears its record; tab2 still holds the conversation.
	delete(f.records, "tab1")
	f.sync.pass(t.Context(), set)
	if got := set.aliases["tab1"]; got == aliasThreadA {
		t.Errorf("tab1 kept alias %q after it dropped the conversation", got)
	}
	if got := set.aliases["tab2"]; got != aliasThreadA {
		t.Errorf("tab2 alias = %q once tab1 dropped the conversation, want %q", got, aliasThreadA)
	}

	resets := 0
	f.sync.pass(t.Context(), set)
	for _, c := range set.aliasCalls {
		if c == "tab1=<reset>" {
			resets++
		}
	}
	if resets != 1 {
		t.Errorf("tab1 alias resets = %d over two passes, want 1; calls %v", resets, set.aliasCalls)
	}
}

func TestSessionAliasOfANeverMappedTabIsLeftAlone(t *testing.T) {
	f := newTitleFixture(t)
	set := f.setter("tab1")
	f.sync.pass(t.Context(), set)
	if len(set.aliasCalls) != 0 {
		t.Errorf("alias calls = %v for a tab that never named a conversation, want none", set.aliasCalls)
	}
}

// A restored tab starts with its conversation as its address, set by the restorer rather
// than a pass. If its record ends before the first pass, the tab still loses that address.
func TestSessionAliasOfARestoredTabIsDroppedWithItsRecord(t *testing.T) {
	f := newTitleFixture(t)
	set := f.setter("tab1")
	set.aliases = map[terminal.SessionID]string{"tab1": aliasThreadA}

	f.sync.pass(t.Context(), set)
	f.sync.pass(t.Context(), set)
	resets := 0
	for _, c := range set.aliasCalls {
		if c == "tab1=<reset>" {
			resets++
		}
	}
	if resets != 1 || set.aliases["tab1"] == aliasThreadA {
		t.Errorf("tab1 alias %q after %d resets over two passes, want one reset; calls %v",
			set.aliases["tab1"], resets, set.aliasCalls)
	}
}
