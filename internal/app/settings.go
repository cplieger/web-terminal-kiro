package app

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cplieger/access"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/toolbelt/v3"
	"github.com/cplieger/web-terminal-engine/terminalapp"
	"github.com/cplieger/web-terminal-kiro/internal/sandbox"
	"github.com/cplieger/web-terminal-kiro/internal/toolset"
	"golang.org/x/sys/unix"
)

// What a save answers at a field.
const (
	codeFolderNotThere errcode.Code = "folder_not_there"
	codeFolderClosed   errcode.Code = "folder_not_enterable"
	codeAddressNotOpen errcode.Code = "catalog_url_not_usable"
)

// refusals are the codes that the app's own settings and calls answer with.
func refusals() map[errcode.Code]httpwire.Spec {
	refused := func(remediation string) httpwire.Spec {
		return httpwire.Spec{Status: http.StatusUnprocessableEntity, NoEffect: true, Remediation: remediation}
	}
	return map[errcode.Code]httpwire.Spec{
		codeFolderNotThere: refused("There is no such folder in the container. Give the full path of one that is mounted into it."),
		codeFolderClosed:   refused("The user that the container runs as cannot enter this folder. Change its owner or its mode."),
		codeAddressNotOpen: refused("Give an address that begins with https://, at a host on the internet and without a port."),
		codeRescanStopped:  {Status: http.StatusServiceUnavailable, NoEffect: true, RetryAfter: time.Second, Remediation: "The look was given up before it had an answer. Ask again."},
		codePictureNotKept: {Status: http.StatusInternalServerError, Remediation: "The folder for pictures cannot be written to. The log of the server says why."},
	}
}

// Text is what a person types into a field: a path, flags or an address.
type Text string

// Bytes bounds Text by the longest path that Linux takes.
func (Text) Bytes() (lo, hi int) { return 0, 4096 }

// Kiro is the section "kiro": how kiro-cli starts in a new tab.
type Kiro struct {
	// Folder is where a tab starts.
	Folder Text `json:"folder"`
	// Flags go behind `kiro-cli chat`, each set apart by blanks.
	Flags Text `json:"flags"`
	// Fast starts Kiro's engine with flags for many sessions at once.
	Fast bool `json:"high_throughput"`
	// Sandbox lets kiro-cli run its commands in a sandbox, where the container allows one.
	Sandbox bool `json:"sandbox"`
}

// startFolder is where the server itself has started, which the image makes /workspace.
var startFolder, _ = os.Getwd()

func (k Kiro) flags() []string { return strings.Fields(string(k.Flags)) }

// Millis is a length of time in milliseconds, 0 for never.
type Millis int64

// Range bounds Millis by a year. The rule of the section has toolbelt's own bounds.
func (Millis) Range() (lo, hi int64) { return 0, 366 * 24 * 60 * 60 * 1000 }

// Tools is the section "tools": where the catalog of tools comes from.
type Tools struct {
	// CatalogURL is where a newer one is, empty for the published one.
	CatalogURL Text `json:"catalog_url"`
	// RefreshEvery is how often it is looked for.
	RefreshEvery Millis `json:"refresh_every_ms"`
}

// githubToken is the secret of the section "tools".
const githubToken = "github_token"

// ToolsSecrets are the secrets that a save of Tools takes.
type ToolsSecrets struct {
	GitHubToken httpwire.Secret `json:"github_token,omitzero"`
}

// current is what is in force.
type current struct {
	token masked.Secret
	Kiro
	Tools
	guessed bool // the stored Kiro does not count, so this one is what it began with
	unsure  bool // the same of the stored Tools
}

func (c *current) sandbox() sandbox.Choice {
	return sandbox.Choice{On: c.Sandbox, Folder: string(c.Folder)}
}

func (c *current) tools() toolset.Choice {
	return toolset.Choice{Token: c.token, CatalogURL: string(c.CatalogURL), Refresh: time.Duration(c.RefreshEvery) * time.Millisecond, Unsure: c.unsure}
}

// appSettings are the settings that only this app has.
type appSettings struct {
	kiro  *settings.Section[Kiro]
	tools *settings.Section[Tools]
	now   atomic.Pointer[current]
	db    *sqlitestore.DB
	// changed is called with what is in force now, nil until the app has started. With an error
	// the save stays, and the page hears that the app does not go by all of it.
	changed atomic.Pointer[func(*current) error]
}

func newSettings() *appSettings {
	return &appSettings{
		kiro: &settings.Section[Kiro]{Name: nameKiro, Default: func() Kiro { return Kiro{Folder: Text(startFolder)} }},
		tools: &settings.Section[Tools]{
			Name: "tools", Default: func() Tools { return Tools{RefreshEvery: Millis(toolbelt.DefaultCatalogRefresh.Milliseconds())} },
			Secrets: []settings.Secret{{Name: githubToken, For: settings.Always}},
		},
	}
}

func (s *appSettings) sections() []settings.Definition {
	return []settings.Definition{s.kiro, s.tools}
}

func (s *appSettings) rows() []settingsapi.Row {
	return []settingsapi.Row{s.kiroRow(), s.toolsRow()}
}

func (s *appSettings) kiroRow() settingsapi.Row {
	return &settingsapi.Section[Kiro, settingsapi.NoSecrets]{
		Section: s.kiro, Title: "Kiro",
		// Without the sandbox, or with a flag that asks nothing, Kiro does as it likes here.
		Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Trusts, Fields: []string{"flags", nameSandbox}}},
		Codes:   []errcode.Code{codeFolderNotThere, codeFolderClosed, settingsapi.CodeRightMissing},
		Rule: func(ctx context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, was *Kiro, now Kiro) error {
			if was == nil {
				was = new(s.kiro.Default())
			}
			// A flag can allow every command without a question, and the sandbox holds them back.
			if *was != now && !terminalapp.May(ctx, access.RightCommands) {
				return missing(`a change of how Kiro starts needs the right "commands" too`)
			}
			switch err := now.usable(); {
			case errors.Is(err, errFolderNotThere):
				f.Refuse("folder", codeFolderNotThere, "folder")
			case err != nil:
				f.Refuse("folder", codeFolderClosed, "folder")
			}
			return nil
		},
	}
}

func (s *appSettings) toolsRow() settingsapi.Row {
	return &settingsapi.Section[Tools, ToolsSecrets]{
		Section: s.tools, Title: "Tools",
		Codes: []errcode.Code{codeAddressNotOpen, settingsapi.CodeRightMissing},
		Rule: func(ctx context.Context, _ sqlitestore.Queryer, f *settingsapi.Findings, was *Tools, now Tools) error {
			if was == nil {
				was = new(s.tools.Default())
			}
			// The catalog says what is downloaded and run for each tool.
			if was.CatalogURL != now.CatalogURL && !terminalapp.May(ctx, access.RightCommands) {
				return missing(`a change of where the catalog comes from needs the right "commands" too`)
			}
			if now.CatalogURL != "" && !toolset.CanFetch(string(now.CatalogURL)) {
				f.Refuse("catalog_url", codeAddressNotOpen, "catalog_url")
			}
			if e := time.Duration(now.RefreshEvery) * time.Millisecond; e != 0 && (e < toolbelt.MinCatalogRefresh || e > toolbelt.MaxCatalogRefresh) {
				f.RefuseRange("refresh_every_ms", errcode.Range{Min: new(toolbelt.MinCatalogRefresh.Milliseconds()), Max: new(toolbelt.MaxCatalogRefresh.Milliseconds())}, "refresh_every_ms")
			}
			return nil
		},
	}
}

func missing(message string) error {
	return &httpwire.Error{Code: settingsapi.CodeRightMissing, Message: message}
}

var (
	errFolderNotThere = errors.New("the folder where a tab starts is not there: mount it into the container")
	errFolderClosed   = errors.New("the folder where a tab starts cannot be entered: look at who owns it on the host, and the folders above it")
)

// usable says why no tab could start in the folder. The path itself is in no answer and no log.
func (k Kiro) usable() error {
	switch at, err := os.Stat(string(k.Folder)); {
	case !filepath.IsAbs(string(k.Folder)), errors.Is(err, os.ErrNotExist), errors.Is(err, unix.ENOTDIR), err == nil && !at.IsDir():
		return errFolderNotThere
	case err != nil, unix.Access(string(k.Folder), unix.X_OK) != nil:
		return errFolderClosed
	}
	return nil
}

// follow puts in force what db says, and from here on each save does so.
func (s *appSettings) follow(ctx context.Context, db *sqlitestore.DB) (*current, error) {
	s.db = db
	err := s.landed(ctx)
	return s.now.Load(), err
}

func (s *appSettings) landed(ctx context.Context) error {
	return s.db.Read(ctx, func(ctx context.Context, t *sqlitestore.Tx) error {
		k, sound, err := terminalapp.InForce(ctx, t, s.kiro)
		if err != nil {
			return err
		}
		tools, known, err := terminalapp.InForce(ctx, t, s.tools)
		if err != nil {
			return err
		}
		token, _, err := s.tools.Secret(ctx, t, githubToken)
		if err != nil {
			return err
		}
		now := &current{Kiro: k, Tools: tools, token: token, guessed: !sound, unsure: !known}
		s.now.Store(now)
		if changed := s.changed.Load(); changed != nil {
			return (*changed)(now)
		}
		return nil
	})
}
