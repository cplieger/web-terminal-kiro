package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/cplieger/access"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/web-terminal-engine/terminalapp"
)

// pictures is the folder for pasted pictures. It is outside the projects, so that none lands in
// a repository. The page knows it too (page/web/app.json), and a test links another one in.
var pictures = "/uploads"

const (
	// maxPicture bounds one. The page makes a large one smaller before it sends it.
	maxPicture = 256 << 20
)

// KiroState is how kiro-cli is.
type KiroState struct {
	// Version is the one that a new tab starts, absent while there is none.
	Version string `json:"version,omitempty"`
	// Reason says why no tab can start, absent while one can.
	Reason string `json:"reason,omitempty"`
	// Ready says that a tab can start.
	Ready bool `json:"ready"`
}

// Picture is where a picture was put.
type Picture struct {
	Path string `json:"path"`
}

// endings are the kinds of picture that kiro-cli takes, each with the ending of its file.
var endings = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp"}

func endpoints() []httpwire.Endpoint {
	state := reflect.TypeFor[KiroState]()
	return []httpwire.Endpoint{
		{
			Name: "kiro.get", Method: http.MethodGet, Path: "/kiro", Response: state,
			Summary:     "How kiro-cli is: its version, and why no tab can start.",
			Description: "It says nothing of the account at AWS: a tab asks for that sign-in by itself.",
			Access:      terminalapp.Scoped(access.RightView),
		},
		{
			Name: "kiro.rescan", Method: http.MethodPost, Path: "/kiro/rescan", Response: state,
			Summary:     "Look again which kiro-cli is installed.",
			Description: "For a repair by hand in the container: the server takes the version that lies there now. It downloads nothing.",
			Codes:       []errcode.Code{codeRescanStopped}, Access: terminalapp.Scoped(access.RightSettings),
		},
		{
			Name: "pictures.add", Method: http.MethodPost, Path: "/pictures/add",
			RequestTypes: []string{"image/jpeg", "image/png", "image/webp"}, MaxBody: maxPicture, Response: reflect.TypeFor[Picture](),
			Summary:     "Put a picture where kiro-cli can read it.",
			Description: "The body is the picture. Type the path of the answer into a tab, and kiro-cli takes the picture with the next message.",
			Codes:       []errcode.Code{codePictureNotKept}, Access: terminalapp.Scoped(access.RightCommands),
		},
	}
}

const (
	codeRescanStopped  errcode.Code = "kiro_rescan_stopped"
	codePictureNotKept errcode.Code = "picture_not_kept"
)

// Rows are what the app adds to the calls of every terminal app. p is nil for the program that
// writes the documents.
func (a *App) rows(p *parts) terminalapp.Rows {
	all := codes()
	all[codeRescanStopped] = httpwire.Spec{Status: http.StatusServiceUnavailable, NoEffect: true, RetryAfter: time.Second, Remediation: "The look was given up before it had an answer. Ask again."}
	all[codePictureNotKept] = httpwire.Spec{Status: http.StatusInternalServerError, Remediation: "The folder for pictures cannot be written to. The log of the server says why."}
	return terminalapp.Rows{
		Codes: all, Endpoints: endpoints(),
		Areas: []httpwire.Area{
			{Name: nameKiro, Description: "The kiro-cli that runs in each tab."},
			{Name: "pictures", Description: "Pictures for kiro-cli."},
		},
		Bindings: []httpwire.Binding{
			httpwire.Bind("kiro.get", func(context.Context, httpwire.NoParts) (KiroState, error) { return p.state(), nil }),
			httpwire.Bind("kiro.rescan", func(ctx context.Context, _ httpwire.NoParts) (KiroState, error) {
				if _, done := p.kiro.Rescan(ctx); !done {
					return KiroState{}, &httpwire.Error{Code: codeRescanStopped}
				}
				return p.state(), nil
			}),
			httpwire.Bind("pictures.add", func(ctx context.Context, c httpwire.NoParts) (Picture, error) {
				return keepPicture(ctx, pictures, c.UploadType, c.Upload, time.Now())
			}),
		},
	}
}

// Rows are those of the app for the program that writes the documents.
func (a *App) Rows() terminalapp.Rows { return a.rows(nil) }

func (p *parts) state() KiroState {
	ok, why := p.kiro.Ready()
	return KiroState{Version: p.kiro.Version(), Ready: ok, Reason: why}
}

// keepPicture writes picture into dir under a name of this server's own.
func keepPicture(ctx context.Context, dir, kind string, picture io.Reader, now time.Time) (Picture, error) {
	fail := func(err error) (Picture, error) {
		slog.WarnContext(ctx, "pictures.add.failed", "detail", "The folder for pictures cannot be written to.", "error", err)
		return Picture{}, &httpwire.Error{Code: codePictureNotKept}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fail(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = root.Close() }()
	name, err := freeName(root, "pasted-"+now.UTC().Format("2006-01-02T15-04-05"), endings[kind])
	if err != nil {
		return fail(err)
	}
	if _, err := filesafe.WriteReaderInRoot(ctx, root, name, picture, filesafe.WithMaxBytes(maxPicture)); err != nil {
		return fail(errors.Join(err, root.Remove(name)))
	}
	slog.InfoContext(ctx, "pictures.add.done", "name", name)
	return Picture{Path: filepath.Join(dir, name)}, nil
}

// freeName takes a name that no picture has, by making an empty file of it: two pictures can
// come in one second, from two devices at once too.
func freeName(root *os.Root, stem, ending string) (string, error) {
	for n := 1; ; n++ {
		name := stem + ending
		if n > 1 {
			name = fmt.Sprintf("%s-%d%s", stem, n, ending)
		}
		f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			return name, f.Close()
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
}
