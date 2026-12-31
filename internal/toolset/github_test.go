package toolset

import (
	"io"
	"log/slog"
	"net/http"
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
		newForgeLimitReporter().observe(j)
		if got := records.Count("rate limit"); got != 0 {
			t.Fatalf("observe logged %q for %s", records.Messages(), name)
		}
	}
	newForgeLimitReporter().observe(rateLimitedJob(limit))
	if got := records.CountLevel(slog.LevelWarn, gitHubLimitMsg); got != 1 {
		t.Errorf("log = %q, want one rate-limit Warn for the rate-limited job, got %d", records.Messages(), got)
	}
}

// Serial: capture.Default mutates the global logger.
func TestForgeLimitReporter_reportNamesTheFixForAnonymousRequests(t *testing.T) {
	records := capture.Default(t)
	r := newForgeLimitReporter()
	resetAt := time.Date(2026, 10, 5, 21, 30, 0, 0, time.UTC)
	r.report(toolbelt.ForgeRateLimit{Family: gitHubFamily, ResetAt: toolbelt.UnixMillis(resetAt.UnixMilli())}, resetAt.Add(-time.Hour))

	if got := records.CountLevel(slog.LevelWarn, anonymousMsg); got != 1 {
		t.Fatalf("log = %q, want exactly one %q Warn (got %d)", records.Messages(), anonymousMsg, got)
	}
	if got, _ := records.AttrValue(anonymousMsg, "reset_at"); got != "2026-10-05T21:30:00Z" {
		t.Errorf("reset_at = %q, want %q", got, "2026-10-05T21:30:00Z")
	}
	if !records.AttrContains(anonymousMsg, "hint", "in the settings, under Tools") {
		t.Errorf("hint does not name the setting as the fix; log = %q", records.Messages())
	}
	if !records.AttrContains(anonymousMsg, "hint", "retry after reset_at") {
		t.Errorf("hint does not point at reset_at as the time to retry; log = %q", records.Messages())
	}
}

// Serial: capture.Default mutates the global logger.
func TestForgeLimitReporter_reportSaysThatTheTokenHasItsOwnLimit(t *testing.T) {
	records := capture.Default(t)
	r := newForgeLimitReporter()
	resetAt := time.Date(2026, 10, 5, 22, 0, 0, 0, time.UTC)
	r.report(toolbelt.ForgeRateLimit{Family: gitHubFamily, ResetAt: toolbelt.UnixMillis(resetAt.UnixMilli()), Authenticated: true}, resetAt.Add(-time.Hour))

	if got := records.CountLevel(slog.LevelWarn, tokenLimitMsg); got != 1 {
		t.Fatalf("log = %q, want exactly one %q Warn (got %d)", records.Messages(), tokenLimitMsg, got)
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
			r := newForgeLimitReporter()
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
	r := newForgeLimitReporter()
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
		rl  toolbelt.ForgeRateLimit
		msg capture.Message
	}{
		"with a token":    {rl: toolbelt.ForgeRateLimit{Family: gitHubFamily, Authenticated: true}, msg: tokenLimitMsg},
		"without a token": {rl: toolbelt.ForgeRateLimit{Family: gitHubFamily}, msg: anonymousMsg},
		"on GitLab":       {rl: toolbelt.ForgeRateLimit{Family: gitLabFamily}, msg: gitLabLimitMsg},
	} {
		t.Run(name, func(t *testing.T) {
			records := capture.Default(t)
			r := newForgeLimitReporter()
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

func readerOf(t *testing.T, wire http.RoundTripper) *github {
	t.Helper()
	g := &github{opts: []forgeapi.Option{forgeapi.WithWireTransport(wire), forgeapi.WithRetries(0)}}
	t.Cleanup(g.close)
	return g
}

// Each read goes to api.github.com with the token of that moment, and none without one. Opening
// a client sends nothing, so an app without a network starts all the same.
func TestGitHub_readsWithTheTokenOfTheMoment(t *testing.T) {
	records := capture.Default(t)
	wire := &recordingTransport{}
	g := readerOf(t, wire)
	repo, err := forgeapi.RepoAt(forgeapi.FamilyGitHub, "owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"", "sentinel-first", "sentinel-second", ""} {
		before := len(wire.requests())
		if err := g.set(t.Context(), masked.NewSecret(token)); err != nil {
			t.Fatal(err)
		}
		if sent := wire.requests()[before:]; len(sent) != 0 {
			t.Errorf("with the token %q, opening the client sent %q", token, sent)
		}
		_, _ = g.LatestRelease(t.Context(), repo)
		want := "api.github.com/repos/owner/repo/releases/latest "
		if token != "" {
			want += "Bearer " + token
		}
		if sent := wire.requests()[before:]; !slices.Contains(sent, want) {
			t.Errorf("with the token %q the read was %q, want %q among it", token, sent, want)
		}
	}
	if with, without := records.CountExact("tools: GitHub release and tag reads carry a token"), records.CountLevel(slog.LevelInfo, "carry no token"); with != 2 || without != 2 {
		t.Errorf("log = %q, want each change said once", records.Messages())
	}
	for _, r := range records.Records() {
		r.Attrs(func(a slog.Attr) bool {
			if strings.Contains(r.Message+a.Value.String(), "sentinel") {
				t.Errorf("the log has the token: %s", r.Message)
			}
			return true
		})
	}
}

// The same token again keeps the client, with what it knows of GitHub's limits.
func TestGitHub_keepsItsClientForTheSameToken(t *testing.T) {
	g := readerOf(t, &recordingTransport{})
	for range 2 {
		if err := g.set(t.Context(), masked.NewSecret("sentinel")); err != nil {
			t.Fatal(err)
		}
	}
	first := g.ForgeClient()
	if err := g.set(t.Context(), masked.NewSecret("sentinel")); err != nil || g.ForgeClient() != first {
		t.Errorf("a new client for the same token (%v)", err)
	}
	if cfg := toolsConfig(&Config{Root: t.TempDir()}, g, nil); cfg.GitHub != g || cfg.GitLab != nil {
		t.Errorf("the engine reads GitHub through %v and GitLab through %v, want this one for GitHub alone", cfg.GitHub, cfg.GitLab)
	}
}
