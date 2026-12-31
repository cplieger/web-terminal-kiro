package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"sync/atomic"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/web-terminal-engine/v6/terminal"
	"github.com/cplieger/web-terminal-kiro/internal/kiro"
)

// tabsPart holds the open tabs over a restart: their order, their names, and the conversation
// that each one's kiro-cli has reported. "unread" is what a start could not read, kept as it was.
var tabsPart = sqlitestore.Part{
	Name:  "kept_tabs",
	Steps: []sqlitestore.Step{{SQL: `create table kept_tabs(name text not null primary key check(name in ('open', 'unread')), tabs text not null) strict`}},
}

const saveTabs = `insert into kept_tabs(name, tabs) values(?, ?) on conflict(name) do update set tabs = excluded.tabs`

// tabs are the ones that the store holds, from before anything can save over them.
type tabs struct {
	db      *sqlitestore.DB
	kept    *terminal.SessionSet // nil for none
	settled chan struct{}        // closes once this app opens no tab by itself any more
	// pending is true until the kept tabs are back. No other tab opens before that, since it
	// could take the address of one of them.
	pending atomic.Bool
}

func readTabs(ctx context.Context, db *sqlitestore.DB) (*tabs, error) {
	t := &tabs{db: db, settled: make(chan struct{})}
	var text string
	var found bool
	err := db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		text, found, err = sqlitestore.One(ctx, tx, func(r *sql.Rows) (s string, err error) {
			err = r.Scan(&s)
			return s, err
		}, `select tabs from kept_tabs where name = 'open'`)
		return err
	})
	if err != nil || !found {
		return t, err
	}
	set, err := terminal.ParseSessionSet([]byte(text))
	if err != nil {
		slog.ErrorContext(ctx, "tabs.restore.unreadable", "detail", "No tab comes back. The list is kept in the store as \"unread\".", "error", err)
		err = t.write(ctx, "unread", text)
		return t, err
	}
	if len(set.Sessions) > 0 {
		t.kept = &set
		t.pending.Store(true)
	}
	return t, nil
}

func (t *tabs) write(ctx context.Context, name, text string) error {
	return t.db.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := tx.ExecContext(ctx, saveTabs, name, text)
		return err
	})
}

// options have the session manager save the tabs, and keep those of before until they are back.
func (t *tabs) options() []terminal.ManagerOption {
	o := []terminal.ManagerOption{terminal.WithSessionSetSave(func(ctx context.Context, set terminal.SessionSet) error {
		text, err := json.Marshal(set)
		if err != nil {
			return err
		}
		return t.write(ctx, "open", string(text))
	}, nil)}
	if t.kept != nil {
		o = append(o, terminal.WithPendingRestore(t.kept))
	}
	return o
}

// restore opens the kept tabs again once ready says that a tab can start, each with the
// conversation it had. It ends with ctx.
func (t *tabs) restore(ctx context.Context, m *terminal.SessionManager, w *kiro.Watch, folder string, build func(*kiro.Restored) func(terminal.SessionID) *terminal.Handler, ready func() bool) {
	defer close(t.settled)
	if t.kept != nil {
		w.NewRestorer(folder, t.kept, build, &t.pending).Run(ctx, m, ready)
	}
}

// drained waits until no tab is being opened by the app itself.
func (t *tabs) drained(ctx context.Context) {
	select {
	case <-t.settled:
	case <-ctx.Done():
	}
}
