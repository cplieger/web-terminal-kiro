package kiro

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// kiroNamed writes kiro-cli's names file as kiro-cli does, by a rename over the old one.
func (f *titleFixture) kiroNamed(body string) {
	f.t.Helper()
	path := filepath.Join(f.home, ".kiro", "sessions", kiroNamesFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path+".tmp", []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		f.t.Fatal(err)
	}
}

// A name given in kiro-cli goes before the conversation's own title, follows the next one,
// and the own title is back when the name is taken back.
func TestKiroNameShowsOnTheTab(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "own title"))
	set := f.setter("tab1")

	f.kiroNamed(`{"` + titleThreadA + `":{"bookmarked":false,"tags":[],"title":"Kitchen lights"}}`)
	f.sync.pass(t.Context(), set)
	f.sync.pass(t.Context(), set)
	f.kiroNamed(`{"` + titleThreadA + `":{"bookmarked":true,"tags":["home"],"title":"Garden lights"}}`)
	f.sync.pass(t.Context(), set)
	f.kiroNamed(`{"` + titleThreadA + `":{"bookmarked":true,"tags":["home"]}}`)
	f.sync.pass(t.Context(), set)

	want := []string{"tab1=Kitchen lights", "tab1=Garden lights", "tab1=own title"}
	if !slices.Equal(set.calls, want) {
		t.Errorf("pushed %q, want %q", set.calls, want)
	}
}

// kiro-cli writes one conversation's id in several forms and treats them as one.
func TestKiroNameIsFoundUnderEveryFormOfTheID(t *testing.T) {
	uuid := strings.TrimPrefix(titleThreadA, "sess_")
	for _, key := range []string{titleThreadA, uuid, strings.ToUpper(uuid), "cli_" + uuid + "_a-1"} {
		t.Run(key, func(t *testing.T) {
			f := newTitleFixture(t)
			f.mapping("tab1", titleThreadA)
			f.kiroNamed(`{"` + key + `":{"title":"Named"},"` + titleThreadB + `":{"title":"another"}}`)
			set := f.setter("tab1")
			f.sync.pass(t.Context(), set)
			if !slices.Equal(set.calls, []string{"tab1=Named"}) {
				t.Errorf("pushed %q, want the name", set.calls)
			}
		})
	}
}

// A remote conversation has no record here, so its name is all a tab can show of it.
func TestKiroNameOfACloudConversation(t *testing.T) {
	f := newTitleFixture(t)
	f.records["tab1"] = &terminal.ProgramResume{Argv: kiroCloudArgv(titleThreadA)}
	set := f.setter("tab1")
	f.kiroNamed(`{"` + titleThreadA + `":{"title":"Remote work"}}`)
	f.sync.pass(t.Context(), set)
	f.kiroNamed(`{}`)
	f.sync.pass(t.Context(), set)
	if want := []string{"tab1=Remote work", "tab1="}; !slices.Equal(set.calls, want) {
		t.Errorf("pushed %q, want %q", set.calls, want)
	}
}

// A name taken back leaves nothing behind, also when the conversation has no title yet.
func TestKiroNameTakenBackFromAnUntitledConversation(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, placeholderTitle))
	set := f.setter("tab1")
	f.kiroNamed(`{"` + titleThreadA + `":{"title":"` + placeholderTitle + `"}}`)
	f.sync.pass(t.Context(), set)
	f.kiroNamed(`{}`)
	f.sync.pass(t.Context(), set)
	if want := []string{"tab1=" + placeholderTitle, "tab1="}; !slices.Equal(set.calls, want) {
		t.Errorf("pushed %q, want the name, then none: what a person typed is no placeholder", set.calls)
	}
}

// Two names for one conversation: the one under the id the tab reports, else always the same.
func TestKiroNameUnderTwoFormsOfTheID(t *testing.T) {
	uuid := strings.TrimPrefix(titleThreadA, "sess_")
	for name, tc := range map[string]struct{ body, want string }{
		"the reported id wins": {`{"` + uuid + `":{"title":"bare"},"` + titleThreadA + `":{"title":"reported"}}`, "reported"},
		"else the first id":    {`{"cli_` + uuid + `_b":{"title":"b"},"cli_` + uuid + `_a":{"title":"a"}}`, "a"},
	} {
		t.Run(name, func(t *testing.T) {
			for range 20 { // map order differs from run to run
				f := newTitleFixture(t)
				f.mapping("tab1", titleThreadA)
				f.kiroNamed(tc.body)
				set := f.setter("tab1")
				f.sync.pass(t.Context(), set)
				if !slices.Equal(set.calls, []string{"tab1=" + tc.want}) {
					t.Fatalf("pushed %q, want %q", set.calls, tc.want)
				}
			}
		})
	}
}

// A file that cannot be read changes nothing; one that is gone takes the names with it.
func TestKiroNameStaysWhileTheFileIsUnreadable(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.session("hash0", titleThreadA, titleJSON(titleThreadA, "own title"))
	set := f.setter("tab1")
	path := filepath.Join(f.home, ".kiro", "sessions", kiroNamesFile)
	f.kiroNamed(`{"` + titleThreadA + `":{"title":"Named"}}`)
	f.sync.pass(t.Context(), set)

	for _, body := range []string{`{"`, `[]`, `"text"`, `null`, `{"x":{"title":"` + strings.Repeat("x", kiroNamesLimit) + `"}}`} {
		f.kiroNamed(body)
		f.sync.pass(t.Context(), set)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "names.json")
	if err := os.WriteFile(elsewhere, []byte(`{"`+titleThreadA+`":{"title":"from elsewhere"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, path); err != nil {
		t.Fatal(err)
	}
	f.sync.pass(t.Context(), set)
	if want := []string{"tab1=Named"}; !slices.Equal(set.calls, want) {
		t.Fatalf("pushed %q, want %q", set.calls, want)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	f.sync.pass(t.Context(), set)
	if want := []string{"tab1=Named", "tab1=own title"}; !slices.Equal(set.calls, want) {
		t.Errorf("pushed %q, want %q", set.calls, want)
	}
}

// One odd entry hides no other, and a name is text for a tab, not for a terminal.
func TestKiroNameReadsWhatItCan(t *testing.T) {
	f := newTitleFixture(t)
	f.mapping("tab1", titleThreadA)
	f.mapping("tab2", titleThreadB)
	f.mapping("tab3", titleThreadC)
	f.session("hash0", titleThreadB, titleJSON(titleThreadB, "own title"))
	f.kiroNamed(`{"` + titleThreadA + `":{"title":"a\u001b[31mb\u202e"},"` +
		titleThreadB + `":{"title":7},"` + titleThreadC + `":null,"other":[1]}`)
	set := f.setter("tab1", "tab2", "tab3")
	f.sync.pass(t.Context(), set)
	if want := []string{"tab1=a [31mb", "tab2=own title"}; !slices.Equal(set.calls, want) {
		t.Errorf("pushed %q, want %q", set.calls, want)
	}
}

// The poller runs every few seconds, so an unchanged file is not read again.
func TestKiroNamesReadsAChangedFileOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), kiroNamesFile)
	when := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	write := func(body string, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	var n kiroNames
	write(`{"a":{"title":"one"}}`, when)
	n.refresh(t.Context(), path)
	write(`{"a":{"title":"two"}}`, when)
	n.refresh(t.Context(), path)
	if got := n.name("a"); got != "one" {
		t.Errorf("name = %q after a write the file's stamp does not show, want the one read", got)
	}
	write(`{"a":{"title":"two"}}`, when.Add(time.Second))
	n.refresh(t.Context(), path)
	if got := n.name("a"); got != "two" {
		t.Errorf("name = %q, want the new one", got)
	}
}
