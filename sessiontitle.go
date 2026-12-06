package main

// Tab titles come from kiro-cli's own session record, not terminal.WithInputTitle: rebuilding
// a submitted line from raw bytes fuses text a discard key (Escape, Ctrl-U) dropped onto the
// next prompt. A tab's record is the conversation its OSC 7577 report names (kiroConversation).
// A workflow step never reports: kiro-cli builds step and member runtimes without the reporter
// (tui.js RX), so a tab's mapping is always its own conversation.

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"unicode/utf8"

	"github.com/cplieger/go/filesafe"
	"github.com/cplieger/go/textsafe"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
)

const (
	// maxRecordFileBytes bounds a read of a session.json; larger is corrupt or hostile. A
	// real one is tens of KiB, most of it the steering kiro-cli copies in, so the bound
	// leaves it room to grow: a restore defers a record over it.
	maxRecordFileBytes = 1 << 20

	// placeholderTitle is kiro's "no title yet" value, read as absent.
	placeholderTitle = "New Session"
)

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
	// sessionsRoot is $HOME/.kiro/sessions; titleRecord and sessionRecord scan its hash level.
	sessionsRoot string
}

// newSessionTitleSync builds the syncer over the HOME kiro-cli writes.
func newSessionTitleSync(home string) *sessionTitleSync {
	if home == "" {
		// An empty HOME makes sessionsRoot relative to the server's cwd.
		slog.Warn("HOME is empty; kiro-cli session titles cannot be resolved and tabs keep the automatic name ladder",
			"hint", "the image sets HOME=/config/home; a compose environment entry that blanks it disables tab titles")
	}
	return &sessionTitleSync{
		sessionsRoot: filepath.Join(home, ".kiro", "sessions"),
		pushed:       make(map[terminal.SessionID]pushedTitle),
		aliasRefused: make(map[terminal.SessionID]string),
	}
}

// pass runs one sweep over one liveness snapshot: map each live tab to the conversation its
// record names, push that conversation's title if it changed, and forget closed tabs.
func (s *sessionTitleSync) pass(ctx context.Context, mgr sessionNamer) {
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
		slog.Debug("session title: no live tab names a kiro-cli conversation; every tab keeps the automatic name ladder",
			"live_tabs", len(live),
			"hint", "kiro-cli reports a tab's conversation over OSC 7577 once a chat loads, and only when its home is $HOME/.kiro: a KIRO_HOME pointing anywhere else turns every report into a clear")
	}
}

// syncOne pushes the title of the conversation tabID holds when it changed.
func (s *sessionTitleSync) syncOne(ctx context.Context, mgr sessionNamer, tabID terminal.SessionID, conv kiroResume) {
	previous, pushed := s.pushed[tabID]
	repointed := pushed && previous.conv != conv
	title := ""
	if !conv.cloud { // a remote conversation has no local record
		if raw := s.titleRecord(ctx, conv.id); raw != nil {
			title = titleFromRecord(conv.id, raw)
		}
	}
	if title == "" {
		if repointed {
			s.clearTitle(mgr, tabID)
		}
		return
	}
	if pushed && !repointed && previous.title == title {
		return
	}
	// False: the tab closed after this sweep's liveness snapshot.
	if !mgr.SetSessionTitle(tabID, title) {
		delete(s.pushed, tabID)
		return
	}
	s.pushed[tabID] = pushedTitle{conv: conv, title: title}
	// The title is the user's first message, so only its length is logged; the tab id is
	// the /ws capability and is never logged, in any form.
	slog.Debug("session title: adopted kiro session title",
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
		slog.Debug("session title: URL alias not applied; retried while the tab stays live and mapped",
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
	// recordMissing: the store, or every hash directory, holds no session.json naming the id.
	recordMissing recordState = iota
	// recordPresent: a session.json naming the id was read.
	recordPresent
	// recordUnknown: the store could not be listed, so the record may exist.
	recordUnknown
	// recordUnreadable: a session.json exists that kiro-cli cannot load either: not a regular
	// file once links are followed, one this user cannot open, over maxRecordFileBytes, not
	// JSON naming an id, or below a linked hash directory.
	recordUnreadable
)

// titleRecord returns the first of kiroID's session.json files this server reads as a
// regular, non-symlink file within maxRecordFileBytes whose own "id" is kiroID, nil when
// there is none: a file naming another id is another conversation's.
func (s *sessionTitleSync) titleRecord(ctx context.Context, kiroID string) []byte {
	hashDirs, err := os.ReadDir(s.sessionsRoot)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Debug("session title: kiro session store unreadable", "dir", s.sessionsRoot, "error", err)
		}
		return nil
	}
	for _, hd := range hashDirs {
		if !hd.IsDir() {
			continue
		}
		raw, err := readSmallFile(ctx, filepath.Join(s.sessionsRoot, hd.Name(), kiroID, "session.json"), maxRecordFileBytes)
		var id string
		if err == nil {
			id, err = recordID(raw)
		}
		switch {
		case err == nil && id == kiroID:
			return raw
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			slog.Debug("session title: session.json unreadable", "kiro_session", kiroID, "error", err)
		}
	}
	return nil
}

// sessionRecord looks kiroID's record up the way kiro-cli loads it, links below the hash
// directory followed, and returns the directory of the first session.json whose own "id" is
// kiroID. A file naming another id is another conversation's and is passed over. When none
// matches, a candidate that exists but cannot be loaded makes the answer recordUnreadable,
// with its directory: kiro-cli 3.8.0 resumes a remote session under an id whose local record
// fails (tui.js Lgn).
func (s *sessionTitleSync) sessionRecord(ctx context.Context, kiroID string) (dir string, state recordState) {
	hashDirs, err := os.ReadDir(s.sessionsRoot)
	if err != nil {
		// A missing tree is normal before kiro-cli's first session.
		if errors.Is(err, fs.ErrNotExist) {
			return "", recordMissing
		}
		slog.Debug("session title: kiro session store unreadable", "dir", s.sessionsRoot, "error", err)
		return "", recordUnknown
	}
	state = recordMissing
	for _, hd := range hashDirs {
		candidate := filepath.Join(s.sessionsRoot, hd.Name(), kiroID)
		if hd.Type()&fs.ModeSymlink != 0 {
			if state == recordMissing && linkedHashHolds(candidate) {
				slog.Debug("session title: session record below a linked hash directory", "kiro_session", kiroID)
				state, dir = recordUnreadable, candidate
			}
			continue
		}
		if !hd.IsDir() {
			continue
		}
		id, err := readRecordID(ctx, filepath.Join(candidate, "session.json"))
		switch {
		case err == nil && id == kiroID:
			return candidate, recordPresent
		case err == nil, errors.Is(err, fs.ErrNotExist):
			// Another conversation's record, or the normal miss: a session lives under one
			// hash directory.
		case state == recordMissing:
			slog.Debug("session title: session.json unreadable", "kiro_session", kiroID, "error", err)
			state, dir = recordUnreadable, candidate
		}
	}
	return dir, state
}

// linkedHashHolds reports whether a conversation directory may exist at candidate, below a
// linked hash directory. kiro-cli 3.8.0 refuses such a hash directory (tui.js rwt) and reports
// its lookup incomplete, so the record cannot be loaded locally; a miss or ENOTDIR is its absent.
func linkedHashHolds(candidate string) bool {
	_, err := os.Lstat(candidate)
	return !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR)
}

// errNoRecordID is a session.json that decodes but names no id.
var errNoRecordID = errors.New("session.json names no id")

// readRecordID reads the "id" of the session.json at path, following links as kiro-cli does.
// fs.ErrNotExist means no entry at path; a link to nothing is an error of its own.
// O_NONBLOCK keeps a FIFO from blocking the open.
func readRecordID(ctx context.Context, path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 G703 -- a session.json under the kiro session store, picked by this server
	if err != nil {
		if _, lerr := os.Lstat(path); errors.Is(err, fs.ErrNotExist) && lerr == nil { // #nosec G703 -- the same path
			return "", errors.New("session.json is a link to nothing")
		}
		return "", err
	}
	defer func() { _ = f.Close() }() // read-only
	fi, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("session.json is not a regular file")
	}
	raw, err := filesafe.ReadBoundedFile(ctx, f, maxRecordFileBytes)
	if err != nil {
		return "", err
	}
	return recordID(raw)
}

// recordID decodes the "id" of one session.json.
func recordID(raw []byte) (string, error) {
	// kiro-cli reads the exact "id" property (JSON.parse, last duplicate wins); a struct
	// decode would also take "ID" or "Id".
	var rec map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", err
	}
	var id string
	if json.Unmarshal(rec["id"], &id) != nil || id == "" {
		return "", errNoRecordID
	}
	return id, nil
}

// titleFromRecord extracts the title from one session.json, "" when it has none usable.
func titleFromRecord(kiroID string, raw []byte) string {
	var rec struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		slog.Debug("session title: session.json is not decodable",
			"kiro_session", kiroID, "error", err)
		return ""
	}
	// The engine's rung drops only C0 and DEL, so C1, Bidi and U+2028/29 are sanitized here,
	// before the trim, so a control-only title reads as no title.
	title := strings.TrimSpace(textsafe.SanitizeSingleLine(rec.Title))
	if title == placeholderTitle {
		return ""
	}
	return title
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

// validKiroSessionID gates a session id read from a kiro-cli record before it becomes a path
// component.
func validKiroSessionID(id string) bool {
	rest, ok := strings.CutPrefix(id, "sess_")
	if !ok || rest == "" || len(id) > 128 {
		return false
	}
	for i := range len(rest) {
		if c := rest[i]; c != '-' && !isHexDigit(c) {
			return false
		}
	}
	return true
}
