package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"regexp"
	"strings"
)

// kiroNamesFile is kiro-cli's file in its session store for what a person did to
// conversations in it, the names given with "/sessions rename" or on the session dashboard
// among them (tui.js 3.14.0 PQ). kiro-cli shows such a name before the conversation's own
// title.
const kiroNamesFile = "dashboard-meta.json"

// kiroNamesLimit is the largest file kiro-cli itself writes and reads (tui.js 3.14.0 vte).
const kiroNamesLimit = 8 << 20

// kiroNames is the names people gave conversations in kiro-cli, read again when the file
// changes. A file that cannot be read leaves the last ones in place. Poller-goroutine only.
type kiroNames struct {
	byConversation map[string]string // by conversationKey
	read           fs.FileInfo       // the file the names came from, nil for none
	failure        string            // the last failure logged, so one logs once
}

// refresh brings the names up to the file at path.
func (n *kiroNames) refresh(ctx context.Context, path string) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) { // nobody has renamed anything yet
		*n = kiroNames{}
		return
	}
	if err == nil && n.read != nil && os.SameFile(info, n.read) &&
		info.Size() == n.read.Size() && info.ModTime().Equal(n.read.ModTime()) {
		return
	}
	var entries map[string]json.RawMessage
	if err == nil {
		var raw []byte
		if raw, err = readSmallFile(ctx, path, kiroNamesLimit); err == nil {
			err = json.Unmarshal(raw, &entries)
		}
	}
	if err != nil {
		if msg := err.Error(); msg != n.failure {
			n.failure = msg
			slog.Debug("session title: kiro-cli's names for conversations unreadable; the last ones stay", "error", err)
		}
		return
	}
	names := make(map[string]string, len(entries))
	for id, raw := range entries {
		// An entry without a name (a bookmark, a tag), or one kiro-cli would not read either.
		var entry struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		if name := sessionTitle(entry.Title); name != "" {
			names[conversationKey(id)] = name
		}
	}
	*n = kiroNames{byConversation: names, read: info}
}

// name is the name a person gave the conversation id, "" for none.
func (n *kiroNames) name(id string) string {
	return n.byConversation[conversationKey(id)]
}

var kiroIDForms = regexp.MustCompile(`(?i)^(?:(?:sess_)?([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})|cli_([0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12})_[a-z0-9_-]+)$`)

// conversationKey is what the ids kiro-cli uses for one conversation have in common: the
// UUID in "<uuid>", "sess_<uuid>" and "cli_<uuid>_<suffix>", else the id (tui.js 3.14.0 wA).
func conversationKey(id string) string {
	m := kiroIDForms.FindStringSubmatch(id)
	if m == nil {
		return id
	}
	return strings.ToLower(m[1] + m[2])
}
