package main

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/forgeapi/v3"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/slogx/capture"
	"github.com/cplieger/toolbelt/v3"
)

// setGitHubEnv sets exactly the GitHub token variables in vars; the others are unset.
func setGitHubEnv(t *testing.T, vars map[string]string) {
	t.Helper()
	for _, name := range []string{"GH_TOKEN", "GH_TOKEN_FILE", "GITHUB_TOKEN", "GITHUB_TOKEN_FILE"} {
		t.Setenv(name, vars[name])
		if _, set := vars[name]; !set {
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// Serial: t.Setenv forbids t.Parallel.
func TestGitHubToken_readsGHTokenThenGITHUBToken(t *testing.T) {
	file := func(content string) string {
		path := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, tc := range map[string]struct {
		vars      map[string]string
		wantToken string
		wantEnv   string
	}{
		"none set means no token": {},
		"GH_TOKEN alone":          {vars: map[string]string{"GH_TOKEN": "gh-tok"}, wantToken: "gh-tok", wantEnv: "GH_TOKEN"},
		"GITHUB_TOKEN alone":      {vars: map[string]string{"GITHUB_TOKEN": "github-tok"}, wantToken: "github-tok", wantEnv: "GITHUB_TOKEN"},
		"GH_TOKEN wins over GITHUB_TOKEN": {
			vars:      map[string]string{"GH_TOKEN": "gh-tok", "GITHUB_TOKEN": "github-tok"},
			wantToken: "gh-tok", wantEnv: "GH_TOKEN",
		},
		"a trailing newline in the variable is kept": {
			vars: map[string]string{"GH_TOKEN": "gh-tok\n"}, wantToken: "gh-tok\n", wantEnv: "GH_TOKEN",
		},
		"the file's trailing newline is not part of the token": {
			vars: map[string]string{"GH_TOKEN_FILE": file("file-tok\n")}, wantToken: "file-tok", wantEnv: "GH_TOKEN_FILE",
		},
		"the file wins over the variable beside it": {
			vars:      map[string]string{"GH_TOKEN": "gh-tok", "GH_TOKEN_FILE": file("file-tok")},
			wantToken: "file-tok", wantEnv: "GH_TOKEN_FILE",
		},
		"GITHUB_TOKEN_FILE alone": {
			vars: map[string]string{"GITHUB_TOKEN_FILE": file("file-tok")}, wantToken: "file-tok", wantEnv: "GITHUB_TOKEN_FILE",
		},
		"GH_TOKEN wins over GITHUB_TOKEN_FILE": {
			vars:      map[string]string{"GH_TOKEN": "gh-tok", "GITHUB_TOKEN_FILE": file("file-tok")},
			wantToken: "gh-tok", wantEnv: "GH_TOKEN",
		},
	} {
		t.Run(name, func(t *testing.T) {
			setGitHubEnv(t, tc.vars)
			token, env, passedOver := githubToken()
			if len(passedOver) > 0 {
				t.Fatalf("githubToken() passed over %v, want none", passedOver)
			}
			if token.Reveal() != tc.wantToken || env != tc.wantEnv {
				t.Errorf("githubToken() = (%q, %q), want (%q, %q)", token.Reveal(), env, tc.wantToken, tc.wantEnv)
			}
		})
	}
}

// A variable that is set and gives no token does not end the start: it is passed over
// with a warning that names it, and the other pair is asked. The warning holds no path.
func TestGitHubToken_passesOverAVariableThatGivesNoToken(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-file")
	for name, tc := range map[string]struct {
		vars      map[string]string
		wantToken string
		names     string
	}{
		"an empty GH_TOKEN beside another": {vars: map[string]string{"GH_TOKEN": "", "GITHUB_TOKEN": "github-tok"}, wantToken: "github-tok", names: "GH_TOKEN"},
		"a blank GH_TOKEN alone":           {vars: map[string]string{"GH_TOKEN": " \n"}, names: "GH_TOKEN"},
		"a file that is not there": {
			vars: map[string]string{"GH_TOKEN_FILE": missing, "GITHUB_TOKEN": "github-tok"}, wantToken: "github-tok", names: "GH_TOKEN_FILE",
		},
		"an empty GITHUB_TOKEN_FILE": {vars: map[string]string{"GITHUB_TOKEN_FILE": ""}, names: "GITHUB_TOKEN_FILE"},
	} {
		t.Run(name, func(t *testing.T) {
			setGitHubEnv(t, tc.vars)
			token, _, passedOver := githubToken()
			if token.Reveal() != tc.wantToken || len(passedOver) != 1 {
				t.Fatalf("githubToken() = %q, passed over %v, want %q and one passed over", token.Reveal(), passedOver, tc.wantToken)
			}
			if text := passedOver[0].Error(); !strings.Contains(text, tc.names) || strings.Contains(text, missing) {
				t.Errorf("the warning is %q, want %s named and no path", text, tc.names)
			}
		})
	}
}

// recordingTransport answers as GitHub would, without a network: its API
// versions, and 404 for anything else. It records where each request went and
// the credential it carried.
type recordingTransport struct {
	mu   sync.Mutex
	seen []string
}

func (rt *recordingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rt.mu.Lock()
	rt.seen = append(rt.seen, r.URL.Host+r.URL.Path+" "+r.Header.Get("Authorization"))
	rt.mu.Unlock()
	status, body := http.StatusNotFound, `{"message":"Not Found"}`
	if r.URL.Path == "/versions" {
		status, body = http.StatusOK, `["2022-11-28"]`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Github-Request-Id": {"0:0:0:0:0"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    r,
	}, nil
}

func (rt *recordingTransport) requests() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return append([]string(nil), rt.seen...)
}

// The configured token must reach api.github.com as the credential of the
// engine's reads, and opening the client must send nothing, so a start
// without a network still brings the engine up.
func TestOpenGitHubReader_sendsTheTokenWithEachRead(t *testing.T) {
	t.Parallel()
	wire := &recordingTransport{}
	reader, closeReader, err := openGitHubReader(t.Context(), masked.NewSecret("gh-tok"), forgeapi.WithWireTransport(wire), forgeapi.WithRetries(0))
	if err != nil {
		t.Fatalf("openGitHubReader(token) = %v, want a reader", err)
	}
	t.Cleanup(closeReader)
	if reader == nil {
		t.Fatal("openGitHubReader(token) returned a nil reader")
	}
	if got := wire.requests(); len(got) != 0 {
		t.Fatalf("opening the client sent %q, want nothing", got)
	}

	repo, err := forgeapi.RepoAt(forgeapi.FamilyGitHub, "owner/repo")
	if err != nil {
		t.Fatalf("RepoAt: %v", err)
	}
	_, _ = reader.LatestRelease(t.Context(), repo)
	sent := wire.requests()
	if !slices.Contains(sent, "api.github.com/repos/owner/repo/releases/latest Bearer gh-tok") {
		t.Errorf("no latest-release read carried the token to api.github.com; requests %q", sent)
	}
	for _, r := range sent {
		if !strings.HasPrefix(r, "api.github.com/") || !strings.HasSuffix(r, " Bearer gh-tok") {
			t.Errorf("request %q went elsewhere than api.github.com or without the token", r)
		}
	}
}

// The zero token must give the engine no reader at all: a non-nil interface
// holding a nil client would replace the engine's own anonymous client with
// one that panics on its first read.
func TestOpenGitHubReader_withoutATokenLeavesTheEngineItsOwnClient(t *testing.T) {
	t.Parallel()
	reader, closeReader, err := openGitHubReader(t.Context(), masked.Secret{})
	if err != nil || reader != nil || closeReader == nil {
		t.Fatalf("openGitHubReader(zero) = (%v, close set %v, %v), want (nil, close set true, nil)", reader, closeReader != nil, err)
	}
	closeReader()
	if cfg := toolsConfig(&baseTools{}, t.TempDir(), reader, nil); cfg.GitHub != nil {
		t.Errorf("toolsConfig(no reader).GitHub = %v, want nil, the engine's anonymous client", cfg.GitHub)
	}
}

func TestToolsConfig_passesTheGitHubReader(t *testing.T) {
	t.Parallel()
	reader, closeReader, err := openGitHubReader(t.Context(), masked.NewSecret("gh-tok"), forgeapi.WithWireTransport(&recordingTransport{}))
	if err != nil {
		t.Fatalf("openGitHubReader(token): %v", err)
	}
	t.Cleanup(closeReader)
	if cfg := toolsConfig(&baseTools{}, t.TempDir(), reader, nil); cfg.GitHub != reader {
		t.Errorf("toolsConfig(reader).GitHub = %v, want the reader that carries the token", cfg.GitHub)
	}
	if cfg := toolsConfig(&baseTools{}, t.TempDir(), reader, nil); cfg.GitLab != nil {
		t.Errorf("toolsConfig(reader).GitLab = %v, want nil: the token is GitHub's", cfg.GitLab)
	}
}

// A configured token must reach no log line, while the boot record still says
// which variable supplied it. Serial: capture.Default mutates the global logger.
func TestStartTools_namesTheTokenVariableNeverTheToken(t *testing.T) {
	const secret = "gh-tok-never-logged"
	records := capture.Default(t)
	dir := t.TempDir()
	rt := startTools(t.Context(), &baseTools{
		configDir:      dir,
		catalogPath:    filepath.Join(dir, "absent-catalog.json"),
		githubToken:    masked.NewSecret(secret),
		githubTokenEnv: "GH_TOKEN",
	})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.close)

	if got, ok := records.AttrValue("tools: GitHub release and tag reads carry a token", "env"); !ok || got != "GH_TOKEN" {
		t.Errorf("token record env = %q (present=%v), want %q; log = %q", got, ok, "GH_TOKEN", records.Messages())
	}
	for _, r := range records.Records() {
		leaked := strings.Contains(r.Message, secret)
		r.Attrs(func(a slog.Attr) bool {
			leaked = leaked || strings.Contains(a.Value.String(), secret)
			return !leaked
		})
		if leaked {
			t.Errorf("log record %q carries the token value", r.Message)
		}
	}
}

func TestStartTools_saysWhenGitHubRequestsCarryNoToken(t *testing.T) {
	records := capture.Default(t)
	dir := t.TempDir()
	rt := startTools(t.Context(), &baseTools{configDir: dir, catalogPath: filepath.Join(dir, "absent-catalog.json")})
	if rt.engine == nil {
		t.Fatal("engine is nil for an existing config dir; want a running tools engine")
	}
	t.Cleanup(rt.close)

	const msg = "tools: GitHub release and tag reads carry no token"
	if got := records.CountLevel(slog.LevelInfo, msg); got != 1 {
		t.Fatalf("log = %q, want exactly one %q Info (got %d)", records.Messages(), msg, got)
	}
	if !records.AttrContains(msg, "hint", "GH_TOKEN") {
		t.Errorf("no-token record hint does not name GH_TOKEN; log = %q", records.Messages())
	}
}

// rateLimitedJob is a failed job in the shape toolbelt reports for a forge
// rate limit.
func rateLimitedJob(rl toolbelt.ForgeRateLimit) *toolbelt.Job {
	return &toolbelt.Job{State: toolbelt.JobFailed, ErrorCode: toolbelt.ErrorCodeForgeRateLimited, RateLimit: &rl}
}

const (
	gitHubLimitMsg   = "tools: a job failed because a GitHub read "
	anonymousMsg     = "tools: a job failed because a GitHub read without a token was refused or held back by rate limiting; jobs that need GitHub reads can fail the same way while it lasts"
	tokenLimitMsg    = "tools: a job failed because a GitHub read with the configured token was refused or held back by rate limiting; jobs that need GitHub reads can fail the same way while it lasts"
	gitLabLimitMsg   = "tools: a job failed because a GitLab read was refused or held back by rate limiting; jobs that need GitLab reads can fail the same way while it lasts"
	gitHubFamily     = "github"
	gitLabFamily     = "gitlab"
	limitResetMillis = 1791192600000
)

// Each fixture lacks exactly one of the three marks of a rate-limit failure,
// so dropping any one check logs for it. Serial: capture.Default mutates the
// global logger.
func TestForgeLimitReporter_observeReportsOnlyRateLimitFailures(t *testing.T) {
	records := capture.Default(t)
	limit := toolbelt.ForgeRateLimit{Family: gitHubFamily, ResetAt: limitResetMillis}
	for name, j := range map[string]*toolbelt.Job{
		"a job that did not fail":   {State: toolbelt.JobDone, ErrorCode: toolbelt.ErrorCodeForgeRateLimited, RateLimit: &limit},
		"a failure of another kind": {State: toolbelt.JobFailed, RateLimit: &limit},
		"a failure with no limit":   {State: toolbelt.JobFailed, ErrorCode: toolbelt.ErrorCodeForgeRateLimited},
	} {
		newForgeLimitReporter("").observe(j)
		if got := records.Count("rate limit"); got != 0 {
			t.Fatalf("observe logged %q for %s", records.Messages(), name)
		}
	}
	newForgeLimitReporter("").observe(rateLimitedJob(limit))
	if got := records.CountLevel(slog.LevelWarn, gitHubLimitMsg); got != 1 {
		t.Errorf("log = %q, want one rate-limit Warn for the rate-limited job, got %d", records.Messages(), got)
	}
}

// Serial: capture.Default mutates the global logger.
func TestForgeLimitReporter_reportNamesTheFixForAnonymousRequests(t *testing.T) {
	records := capture.Default(t)
	r := newForgeLimitReporter("")
	resetAt := time.Date(2026, 10, 5, 21, 30, 0, 0, time.UTC)
	r.report(toolbelt.ForgeRateLimit{Family: gitHubFamily, ResetAt: toolbelt.UnixMillis(resetAt.UnixMilli())}, resetAt.Add(-time.Hour))

	if got := records.CountLevel(slog.LevelWarn, anonymousMsg); got != 1 {
		t.Fatalf("log = %q, want exactly one %q Warn (got %d)", records.Messages(), anonymousMsg, got)
	}
	if got, _ := records.AttrValue(anonymousMsg, "reset_at"); got != "2026-10-05T21:30:00Z" {
		t.Errorf("reset_at = %q, want %q", got, "2026-10-05T21:30:00Z")
	}
	if !records.AttrContains(anonymousMsg, "hint", "GH_TOKEN") {
		t.Errorf("hint does not name GH_TOKEN as the fix; log = %q", records.Messages())
	}
	if !records.AttrContains(anonymousMsg, "hint", "retry after reset_at") {
		t.Errorf("hint does not point at reset_at as the time to retry; log = %q", records.Messages())
	}
}

// Serial: capture.Default mutates the global logger.
func TestForgeLimitReporter_reportNamesTheTokenVariableWhenOneWasSent(t *testing.T) {
	records := capture.Default(t)
	r := newForgeLimitReporter("GITHUB_TOKEN")
	resetAt := time.Date(2026, 10, 5, 22, 0, 0, 0, time.UTC)
	r.report(toolbelt.ForgeRateLimit{Family: gitHubFamily, ResetAt: toolbelt.UnixMillis(resetAt.UnixMilli()), Authenticated: true}, resetAt.Add(-time.Hour))

	if got := records.CountLevel(slog.LevelWarn, tokenLimitMsg); got != 1 {
		t.Fatalf("log = %q, want exactly one %q Warn (got %d)", records.Messages(), tokenLimitMsg, got)
	}
	if got, _ := records.AttrValue(tokenLimitMsg, "token_env"); got != "GITHUB_TOKEN" {
		t.Errorf("token_env = %q, want %q", got, "GITHUB_TOKEN")
	}
	if got := records.Count("without a token"); got != 0 {
		t.Errorf("an authenticated limit logged the anonymous message; log = %q", records.Messages())
	}
}

// One limit can fail a burst of jobs through its client, so the client's
// warnings are a minute apart at least, whatever reset_at each failure
// carries, a short one included. Serial: capture.Default mutates the global
// logger.
func TestForgeLimitReporter_reportLogsAtMostOneLineAMinutePerClient(t *testing.T) {
	limitedAt := time.UnixMilli(limitResetMillis).Add(-time.Hour)
	for name, rl := range map[string]toolbelt.ForgeRateLimit{
		"a reset five seconds away": {Family: gitHubFamily, ResetAt: toolbelt.UnixMillis(limitedAt.Add(5 * time.Second).UnixMilli())},
		"no reset time":             {Family: gitHubFamily},
	} {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)
			r := newForgeLimitReporter("")
			r.report(rl, limitedAt)
			r.report(rl, limitedAt.Add(6*time.Second))
			r.report(toolbelt.ForgeRateLimit{Family: gitHubFamily, ResetAt: limitResetMillis}, limitedAt.Add(time.Minute-time.Millisecond))
			if got := records.CountLevel(slog.LevelWarn, gitHubLimitMsg); got != 1 {
				t.Fatalf("log = %q, want 1 rate-limit Warn within the first minute, got %d", records.Messages(), got)
			}
			r.report(rl, limitedAt.Add(time.Minute))
			if got := records.CountLevel(slog.LevelWarn, gitHubLimitMsg); got != 2 {
				t.Errorf("log = %q, want 2 rate-limit Warns once a minute has passed, got %d", records.Messages(), got)
			}
		})
	}
}

// GitHub with a token, GitHub without one and GitLab are three clients, so
// none hides another's limit, and the GitLab line offers no GitHub token as
// its fix. Serial: capture.Default mutates the global logger.
func TestForgeLimitReporter_reportJudgesEachClientApart(t *testing.T) {
	records := capture.Default(t)
	r := newForgeLimitReporter("GH_TOKEN")
	now := time.UnixMilli(limitResetMillis).Add(-time.Hour)
	r.report(toolbelt.ForgeRateLimit{Family: gitHubFamily, ResetAt: limitResetMillis, Authenticated: true}, now)
	r.report(toolbelt.ForgeRateLimit{Family: gitHubFamily, ResetAt: limitResetMillis}, now)
	r.report(toolbelt.ForgeRateLimit{Family: gitLabFamily, ResetAt: limitResetMillis}, now)

	for _, msg := range []string{tokenLimitMsg, anonymousMsg, gitLabLimitMsg} {
		if got := records.CountLevel(slog.LevelWarn, msg); got != 1 {
			t.Errorf("log = %q, want one %q Warn, got %d", records.Messages(), msg, got)
		}
	}
	if records.AttrContains(gitLabLimitMsg, "hint", "GH_TOKEN") {
		t.Errorf("the GitLab line names GH_TOKEN, which raises no GitLab limit; log = %q", records.Messages())
	}
}

// A limit can arrive with no reset time, and the line must then say so
// instead of pointing at an attribute it omitted. Serial: capture.Default
// mutates the global logger.
func TestForgeLimitReporter_reportSaysWhenNoResetTimeWasNamed(t *testing.T) {
	for name, tc := range map[string]struct {
		tokenEnv string
		rl       toolbelt.ForgeRateLimit
		msg      capture.Message
	}{
		"with a token":    {tokenEnv: "GH_TOKEN", rl: toolbelt.ForgeRateLimit{Family: gitHubFamily, Authenticated: true}, msg: tokenLimitMsg},
		"without a token": {rl: toolbelt.ForgeRateLimit{Family: gitHubFamily}, msg: anonymousMsg},
		"on GitLab":       {rl: toolbelt.ForgeRateLimit{Family: gitLabFamily}, msg: gitLabLimitMsg},
	} {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)
			r := newForgeLimitReporter(tc.tokenEnv)
			r.report(tc.rl, time.Date(2026, 10, 5, 21, 0, 0, 0, time.UTC))

			if got, ok := records.AttrValue(tc.msg, "reset_at"); ok {
				t.Errorf("reset_at = %q for a limit with no reset time, want it absent; log = %q", got, records.Messages())
			}
			if !records.AttrContains(tc.msg, "hint", "no time to retry is known") {
				t.Errorf("hint does not say no time to retry is known; log = %q", records.Messages())
			}
			if records.AttrContains(tc.msg, "hint", "reset_at") {
				t.Errorf("hint names reset_at, which this line does not carry; log = %q", records.Messages())
			}
		})
	}
}
