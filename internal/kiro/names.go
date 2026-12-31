package kiro

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"slices"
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
	byID map[string]string // as kiro-cli wrote the id
	// byConversation is for an id in another form; the first of two in the ids' order.
	byConversation map[string]string
	read           fs.FileInfo // the file last read, good or not, nil for none
	failure        string      // the last failure logged, so one logs once
}

// errNoNames is a names file without the object kiro-cli writes.
var errNoNames = errors.New("no JSON object of at most 8 MiB")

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
		entries, err = readKiroNames(ctx, path, info.Size())
	}
	if errors.Is(err, errNoNames) {
		n.read = info // it stays so until it changes
	}
	if err != nil {
		if msg := err.Error(); msg != n.failure {
			n.failure = msg
			slog.Debug("tabs.title.names_unreadable", "detail", "Kiro's names of conversations cannot be read, so the last ones stay.", "error", err)
		}
		return
	}
	*n = kiroNames{byID: make(map[string]string), byConversation: make(map[string]string), read: info}
	for _, id := range slices.Sorted(maps.Keys(entries)) {
		// An entry without a name (a bookmark, a tag), or one kiro-cli would not read either.
		var entry struct {
			Title string `json:"title"`
		}
		if json.Unmarshal(entries[id], &entry) != nil {
			continue
		}
		name := tabText(entry.Title)
		if name == "" {
			continue
		}
		n.byID[id] = name
		if key := conversationKey(id); n.byConversation[key] == "" {
			n.byConversation[key] = name
		}
	}
}

func readKiroNames(ctx context.Context, path string, size int64) (map[string]json.RawMessage, error) {
	if size > kiroNamesLimit {
		return nil, errNoNames
	}
	raw, err := readSmallFile(ctx, path, kiroNamesLimit)
	if err != nil {
		return nil, err
	}
	var entries map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || entries == nil {
		return nil, errNoNames
	}
	return entries, nil
}

// name is the name a person gave the conversation id, "" for none.
func (n *kiroNames) name(id string) string {
	return cmp.Or(n.byID[id], n.byConversation[conversationKey(id)])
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
