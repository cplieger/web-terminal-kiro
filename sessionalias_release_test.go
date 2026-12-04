package main

import (
	"testing"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

const aliasThreadC = "sess_cccccccc-1111-2222-3333-444444444444"

// Each live tab's address must name the conversation it holds, even when the name it wants
// is the one another tab is giving up in the same pass.
func TestSessionAliasIsReleasedBeforeItIsReassigned(t *testing.T) {
	t.Run("two tabs swap conversations", func(t *testing.T) {
		f := newTitleFixture(t)
		f.mapping("tab1", aliasThreadB)
		f.mapping("tab2", aliasThreadA)
		set := f.setter("tab1", "tab2")
		set.aliases = map[terminal.SessionID]string{"tab1": aliasThreadA, "tab2": aliasThreadB}

		f.sync.pass(t.Context(), set)
		f.sync.pass(t.Context(), set)
		if set.aliases["tab1"] != aliasThreadB || set.aliases["tab2"] != aliasThreadA {
			t.Errorf("aliases after the swap = tab1 %q, tab2 %q; want tab1 %q, tab2 %q; calls %v",
				set.aliases["tab1"], set.aliases["tab2"], aliasThreadB, aliasThreadA, set.aliasCalls)
		}
	})
	t.Run("a tab repoints to a conversation another tab holds", func(t *testing.T) {
		f := newTitleFixture(t)
		f.mapping("tab1", aliasThreadA)
		f.mapping("tab2", aliasThreadA)
		f.mapping("tab3", aliasThreadB)
		set := f.setter("tab1", "tab2", "tab3")
		set.aliases = map[terminal.SessionID]string{"tab1": aliasThreadA, "tab2": aliasThreadB, "tab3": "m3"}

		f.sync.pass(t.Context(), set)
		if got := set.aliases["tab2"]; got == aliasThreadB {
			t.Errorf("tab2 kept alias %q for a conversation it left", got)
		}
		if got := set.aliases["tab1"]; got != aliasThreadA {
			t.Errorf("tab1 alias = %q, want %q", got, aliasThreadA)
		}
		if got := set.aliases["tab3"]; got != aliasThreadB {
			t.Errorf("tab3 alias = %q, want the conversation it holds, %q", got, aliasThreadB)
		}
	})
	t.Run("an alias that agrees is never released", func(t *testing.T) {
		f := newTitleFixture(t)
		f.mapping("tab1", aliasThreadA)
		f.mapping("tab2", aliasThreadC)
		set := f.setter("tab1", "tab2")
		set.aliases = map[terminal.SessionID]string{"tab1": aliasThreadA, "tab2": aliasThreadC}

		f.sync.pass(t.Context(), set)
		if len(set.aliasCalls) != 0 {
			t.Errorf("alias calls = %v for tabs whose aliases match their records, want none", set.aliasCalls)
		}
	})
}
