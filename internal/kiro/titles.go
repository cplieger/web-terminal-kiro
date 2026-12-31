package kiro

// Tab titles come from kiro-cli's own session record, not terminal.WithInputTitle: rebuilding
// a submitted line from raw bytes fuses text a discard key (Escape, Ctrl-U) dropped onto the
// next prompt. A tab's record is the conversation its OSC 7577 report names (kiroConversation).
// A workflow step never reports: kiro-cli builds step and member runtimes without the reporter
// (tui.js RX), so a tab's mapping is always its own conversation.

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"path/filepath"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/kirocli"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

// placeholderTitle is kiro's "no title yet" value, read as absent.
const placeholderTitle = "New Session"

// sessionNamer is the session manager's client title rung (below a user's pin, above the
// automatic cwd ladder) and its URL alias.
type sessionNamer interface {
	SetSessionTitle(id terminal.SessionID, title string) bool
	// SetSessionAlias names the tab's URL after its kiro-cli session. False for an
	// unknown tab, a value outside the engine's alias grammar, or a session another
	// live tab's alias already carries.
	SetSessionAlias(id terminal.SessionID, alias string) bool
	// ResetSessionAlias gives the tab a fresh minted alias. False for an unknown tab.
	ResetSessionAlias(id terminal.SessionID) bool
	// List is the live-tab set, each tab with its OSC 7577 record.
	List() []terminal.SessionInfo
}

// pushedTitle is one tab's last push and the conversation it came from. A local and a cloud
// conversation can share an id, so the source is part of the key.
type pushedTitle struct {
	title string
	conv  kiroResume
	named bool // the title is a name given in kiro-cli
}

// sessionTitleSync reads which kiro-cli conversation each tab holds from its OSC 7577 record,
// pushes that conversation's title onto the engine's client rung and names the tab's URL
// alias after it. A tab with no conversation keeps the automatic name.
type sessionTitleSync struct {
	// pushed is each tab's last push, so syncOne can clear a re-pointed tab's old title.
	// pushed and aliasRefused are poller-goroutine only.
	pushed map[terminal.SessionID]pushedTitle
	// aliasRefused is each tab's refusal last logged, so a refusal logs once and is retried
	// while the tab stays live and mapped. The alias itself is read from the manager's list:
	// the restorer sets it too, so a private copy would miss a restored tab's alias.
	aliasRefused map[terminal.SessionID]string
	// mapped is the tab -> local kiro-session pairing for readers on other goroutines: a tab
	// with no usable title yet is in mapped and absent from pushed. A cloud conversation is
	// left out: its workflow runs are not in the local store, and a local one may share its id.
	mapped atomic.Pointer[map[terminal.SessionID]string]
	// restoring, when set, holds every alias change while it reports true: the restorer
	// elects which tab takes each id, and a tab inserted before its same-id twin would
	// otherwise take the twin's bookmarked address.
	restoring func() bool
	// sessionsRoot is $HOME/.kiro/sessions, the store sessionRecord looks a conversation up in.
	sessionsRoot string
	names        kiroNames
}

// newSessionTitleSync builds the syncer over the HOME kiro-cli writes.
func newSessionTitleSync(home string) *sessionTitleSync {
	if !filepath.IsAbs(home) {
		slog.Warn("kiro.home.not_absolute", "detail", "HOME is no full path, so tabs get no title from Kiro, and those with a conversation are kept for the next start.",
			"home", home,
			"hint", "the image sets HOME=/config/home; a compose environment entry that blanks or relativises it disables tab titles and local tab restore")
	}
	return &sessionTitleSync{
		sessionsRoot: filepath.Join(home, ".kiro", kirocli.SessionsDirName),
		pushed:       make(map[terminal.SessionID]pushedTitle),
		aliasRefused: make(map[terminal.SessionID]string),
	}
}

// pass runs one sweep over one liveness snapshot: map each live tab to the conversation its
// record names, push that conversation's title if it changed, and forget closed tabs.
func (s *sessionTitleSync) pass(ctx context.Context, mgr sessionNamer) {
	if filepath.IsAbs(s.sessionsRoot) {
		s.names.refresh(ctx, filepath.Join(s.sessionsRoot, kiroNamesFile))
	}
	sessions := mgr.List()
	live := make(map[terminal.SessionID]struct{}, len(sessions))
	pairs := make(map[terminal.SessionID]string, len(sessions))
	convs := make([]*kiroResume, len(sessions))
	// Every stale alias is released before any is assigned: in a swap, each tab's new name
	// is the one the other tab still holds.
	for i := range sessions {
		live[sessions[i].ID] = struct{}{}
		holds := ""
		if conv, ok := kiroConversation(sessions[i].ProgramResume); ok {
			convs[i] = &conv
			holds = conv.id
		}
		if s.releaseAlias(mgr, sessions[i].ID, sessions[i].Alias, holds) {
			sessions[i].Alias = ""
		}
	}
	named := 0
	for i := range sessions {
		tabID := sessions[i].ID
		if convs[i] == nil {
			s.clearTitle(mgr, tabID)
			continue
		}
		named++
		if !convs[i].cloud {
			pairs[tabID] = convs[i].id
		}
		s.syncOne(ctx, mgr, tabID, *convs[i])
		s.syncAlias(mgr, tabID, sessions[i].Alias, convs[i].id)
	}
	s.mapped.Store(&pairs)
	s.prune(live)
	if named == 0 && len(live) > 0 {
		// Debug, not Warn: a tab at the device sign-in has no conversation yet.
		slog.Debug("tabs.title.no_conversation", "detail", "No open tab names a conversation, so each has its usual title.",
			"live_tabs", len(live),
			"hint", "kiro-cli reports a tab's conversation over OSC 7577 once a chat loads, and only when its home is $HOME/.kiro: a KIRO_HOME pointing anywhere else turns every report into a clear")
	}
}

// syncOne pushes the title of the conversation tabID holds when it changed.
func (s *sessionTitleSync) syncOne(ctx context.Context, mgr sessionNamer, tabID terminal.SessionID, conv kiroResume) {
	previous, pushed := s.pushed[tabID]
	repointed := pushed && previous.conv != conv
	title := s.names.name(conv.id)
	named := title != ""
	if !named && !conv.cloud { // a remote conversation has no local record
		rec, _, state, err := s.sessionRecord(ctx, conv.id)
		if state == recordPresent {
			title = sessionTitle(rec.Title)
		} else if err != nil {
			slog.Debug("tabs.title.conversation_unreadable", "detail", "Kiro's conversation of this tab cannot be read, so the tab has its usual title.", "kiro_session", conv.id, "error", err)
		}
	}
	if title == "" {
		if repointed || previous.named { // the name was taken back
			s.clearTitle(mgr, tabID)
		}
		return
	}
	if pushed && !repointed && previous.title == title {
		previous.named = named
		s.pushed[tabID] = previous
		return
	}
	// False: the tab closed after this sweep's liveness snapshot.
	if !mgr.SetSessionTitle(tabID, title) {
		delete(s.pushed, tabID)
		return
	}
	s.pushed[tabID] = pushedTitle{conv: conv, title: title, named: named}
	// The title is the user's words, so only its length is logged; the tab id is
	// the /ws capability and is never logged, in any form.
	slog.Debug("tabs.title.taken", "detail", "The tab has the title of its conversation.",
		"kiro_session", conv.id, "title_runes", utf8.RuneCountInString(title))
}

// clearTitle removes the title tabID took from a conversation it no longer holds.
func (s *sessionTitleSync) clearTitle(mgr sessionNamer, tabID terminal.SessionID) {
	if _, ok := s.pushed[tabID]; !ok {
		return
	}
	delete(s.pushed, tabID)
	mgr.SetSessionTitle(tabID, "")
}

// syncAlias names a tab's URL after its kiro session when alias, the tab's current one, is
// not already that. A refused alias is retried while the tab stays live and mapped, so a
// second tab on one session takes the name once the holder closes.
func (s *sessionTitleSync) syncAlias(mgr sessionNamer, tabID terminal.SessionID, alias, kiroID string) {
	if s.aliasesHeld() {
		return
	}
	if alias == kiroID {
		delete(s.aliasRefused, tabID)
		return
	}
	if mgr.SetSessionAlias(tabID, kiroID) {
		delete(s.aliasRefused, tabID)
		return
	}
	if s.aliasRefused[tabID] != kiroID {
		s.aliasRefused[tabID] = kiroID
		slog.Debug("tabs.address.not_taken", "detail", "The tab does not have the address of its conversation yet. It is tried again while the tab is open.",
			"kiro_session", kiroID)
	}
}

// releaseAlias gives tabID a fresh alias when alias, its current one, names a kiro
// conversation other than holds, the one the tab holds now ("" for none), so another tab can
// take that name. A minted alias is left alone, so a released one is reset once. It reports
// whether it reset the alias.
func (s *sessionTitleSync) releaseAlias(mgr sessionNamer, tabID terminal.SessionID, alias, holds string) bool {
	if holds == "" {
		delete(s.aliasRefused, tabID)
	}
	if alias == holds || !validKiroCloudID(alias) || s.aliasesHeld() {
		return false
	}
	return mgr.ResetSessionAlias(tabID)
}

func (s *sessionTitleSync) aliasesHeld() bool {
	return s.restoring != nil && s.restoring()
}

// prune forgets every tab that is not live.
func (s *sessionTitleSync) prune(live map[terminal.SessionID]struct{}) {
	gone := func(id terminal.SessionID) bool {
		_, ok := live[id]
		return !ok
	}
	maps.DeleteFunc(s.pushed, func(id terminal.SessionID, _ pushedTitle) bool { return gone(id) })
	maps.DeleteFunc(s.aliasRefused, func(id terminal.SessionID, _ string) bool { return gone(id) })
}

// mappedSessions returns the tab -> local kiro-session pairing the last sweep published, nil
// before the first. The map is shared and read-only.
func (s *sessionTitleSync) mappedSessions() map[terminal.SessionID]string {
	if pairs := s.mapped.Load(); pairs != nil {
		return *pairs
	}
	return nil
}

// recordState is what sessionRecord learned about one kiro session's record.
type recordState int

const (
	// recordMissing: the store, or every session directory of the id, holds no session.json
	// naming the id.
	recordMissing recordState = iota
	// recordPresent: a session.json naming the id was read.
	recordPresent
	// recordUnknown: kirocli.SessionDirs could not confirm where the id lives, or the store
	// path is relative, so the record may exist; a linked bucket makes every lookup this.
	recordUnknown
	// recordUnreadable: a session.json exists that kirocli.ReadSessionRecord refuses.
	recordUnreadable
)

var errSessionsRootNotAbs = errors.New("the kiro-cli session store path is not absolute: HOME is empty or relative")

// sessionRecord looks kiroID's record up in every bucket and returns the first session.json
// whose own "id" is kiroID, with its directory. A file naming another id is another
// conversation's and is passed over. When none matches, a candidate that exists but cannot be
// read makes the answer recordUnreadable, with its directory: kiro-cli 3.8.0 resumes a remote
// session under an id whose local record fails (tui.js Lgn). err is why the answer is
// recordUnknown or recordUnreadable, nil otherwise.
func (s *sessionTitleSync) sessionRecord(ctx context.Context, kiroID string) (rec kirocli.SessionRecord, dir string, state recordState, err error) {
	id, err := kirocli.ParseSessionID(kiroID)
	if err != nil {
		return rec, "", recordMissing, nil
	}
	// A relative root is not a missing store: os.ReadDir would resolve it against the cwd.
	if !filepath.IsAbs(s.sessionsRoot) {
		return rec, "", recordUnknown, errSessionsRootNotAbs
	}
	dirs, err := kirocli.SessionDirs(s.sessionsRoot, id)
	switch {
	case errors.Is(err, fs.ErrNotExist): // no store before kiro-cli's first session
		return rec, "", recordMissing, nil
	case err != nil:
		return rec, "", recordUnknown, err
	}
	var unreadable error
	for _, candidate := range dirs {
		got, readErr := kirocli.ReadSessionRecord(ctx, candidate)
		switch {
		case readErr == nil && got.ID == id:
			return got, candidate, recordPresent, nil
		case readErr == nil, errors.Is(readErr, fs.ErrNotExist):
			// Another conversation's record, or the normal miss.
		case unreadable == nil:
			unreadable, dir = readErr, candidate
		}
	}
	if unreadable != nil {
		return rec, dir, recordUnreadable, unreadable
	}
	return rec, "", recordMissing, nil
}

// sessionTitle is a record's title as a tab shows it, "" when it has none usable.
func sessionTitle(raw string) string {
	title := tabText(raw)
	if title == placeholderTitle {
		return ""
	}
	return title
}

// tabText is text from kiro-cli's files as a tab shows it. The engine's rung drops only C0
// and DEL, so C1, Bidi and U+2028/29 are sanitized here, before the trim, so a control-only
// text reads as none.
func tabText(raw string) string {
	return strings.TrimSpace(textsafe.SanitizeSingleLine(raw))
}

// readSmallFile reads one regular, non-symlink state file of at most limit bytes, refusing a
// larger one. The caller picks the bound: a lock is a line, a run record holds reports.
func readSmallFile(ctx context.Context, path string, limit int) ([]byte, error) {
	f, _, err := filesafe.OpenRegularNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	return filesafe.ReadBoundedFile(ctx, f, int64(limit))
}
