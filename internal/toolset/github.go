package toolset

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/forgeapi/v3"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/toolbelt/v3"
)

// github answers the engine's reads of github.com (a tool's releases, their files and tags; never
// a download) with the token of the owner's settings, which can change while the engine runs.
type github struct {
	now atomic.Pointer[githubClient]
	// opts are for a test, so that it can answer without a network.
	opts []forgeapi.Option
	mu   sync.Mutex // held while a client is opened
}

type githubClient struct {
	*forgeapi.Client
	token masked.Secret
}

var _ toolbelt.ForgeReader = (*github)(nil)

// set opens a client that carries token, none for the zero one. Opening it sends nothing. The
// token goes out as it is, because GitHub compares the bytes.
func (g *github) set(ctx context.Context, token masked.Secret) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	old := g.now.Load()
	if old != nil && old.token.Equal(token) {
		return nil
	}
	opts := append([]forgeapi.Option{forgeapi.WithMutations(false)}, g.opts...)
	conn := forgeapi.Connection{WebBaseURL: "https://github.com", Family: forgeapi.FamilyGitHub, Anonymous: token.IsZero()}
	if !token.IsZero() {
		src, err := forgeapi.NewStaticSource(conn, token, opts...)
		if err != nil {
			return err
		}
		conn.Credential = src
	}
	client, err := forgeapi.Open(ctx, conn, opts...)
	if err != nil {
		return err
	}
	g.now.Store(&githubClient{Client: client, token: token})
	if token.IsZero() {
		slog.InfoContext(ctx, "tools: GitHub release and tag reads carry no token; GitHub allows 60 requests an hour per IP address",
			"hint", "give a GitHub token in the settings, under Tools, to raise the limit")
	} else {
		slog.InfoContext(ctx, "tools: GitHub release and tag reads carry a token")
	}
	if old != nil {
		old.Close()
	}
	return nil
}

func (g *github) close() {
	if c := g.now.Load(); c != nil {
		c.Close()
	}
}

// ForgeClient is the client that asks GitHub who has built a file.
func (g *github) ForgeClient() *forgeapi.Client { return g.now.Load().Client }

func (g *github) LatestRelease(ctx context.Context, repo forgeapi.RepoRef) (forgeapi.Release, error) {
	return g.ForgeClient().LatestRelease(ctx, repo)
}

func (g *github) ListReleases(ctx context.Context, repo forgeapi.RepoRef, opts ...forgeapi.ListOption) (forgeapi.Page[forgeapi.Release], error) {
	return g.ForgeClient().ListReleases(ctx, repo, opts...)
}

func (g *github) ListTags(ctx context.Context, repo forgeapi.RepoRef, opts ...forgeapi.ListOption) (forgeapi.Page[forgeapi.Tag], error) {
	return g.ForgeClient().ListTags(ctx, repo, opts...)
}

func (g *github) ReleaseByTag(ctx context.Context, repo forgeapi.RepoRef, tag string) (forgeapi.Release, error) {
	return g.ForgeClient().ReleaseByTag(ctx, repo, tag)
}

// forgeLimitReporter turns the engine's forge rate-limit job failures into
// warnings, at most one a minute for each client: the forge library also holds
// reads back to stay within a limit, before or after a refusal, and each held
// read fails its job the same way, so one limit can fail many jobs. The engine
// reports job changes one at a time, so the reporter needs no lock.
type forgeLimitReporter struct {
	// last is when each client's last warning was logged.
	last map[forgeClient]time.Time
}

// forgeClient is the client a limit stopped: the forge, and whether its reads
// carry a credential.
type forgeClient struct {
	family        string
	authenticated bool
}

// limitLineGap is the shortest time between two warnings about one client's
// limits.
const limitLineGap = time.Minute

func newForgeLimitReporter() *forgeLimitReporter {
	return &forgeLimitReporter{last: map[forgeClient]time.Time{}}
}

// observe is the Config.OnJobChanged half.
func (r *forgeLimitReporter) observe(j *toolbelt.Job) {
	if j.State != toolbelt.JobFailed || j.ErrorCode != toolbelt.ErrorCodeForgeRateLimited || j.RateLimit == nil {
		return
	}
	r.report(*j.RateLimit, time.Now())
}

// report logs rl unless its client's last warning is less than limitLineGap
// old.
func (r *forgeLimitReporter) report(rl toolbelt.ForgeRateLimit, now time.Time) {
	client := forgeClient{family: rl.Family, authenticated: rl.Authenticated}
	if last, ok := r.last[client]; ok && now.Sub(last) < limitLineGap {
		return
	}
	r.last[client] = now
	attrs := []any{"secondary", rl.Secondary}
	retry := "no time to retry is known"
	if rl.ResetAt > 0 {
		attrs = append(attrs, "reset_at", time.UnixMilli(int64(rl.ResetAt)).UTC().Format(time.RFC3339))
		retry = "retry after reset_at"
	}
	switch {
	case rl.Family == forgeapi.FamilyGitLab.String():
		attrs = append(attrs, "hint", "GitLab limits requests without a token; "+retry)
		slog.Warn("tools: a job failed because a GitLab read was refused or held back by rate limiting; jobs that need GitLab reads can fail the same way while it lasts", attrs...)
	case rl.Authenticated:
		attrs = append(attrs, "hint", "the limit is the configured token's own; "+retry)
		slog.Warn("tools: a job failed because a GitHub read with the configured token was refused or held back by rate limiting; jobs that need GitHub reads can fail the same way while it lasts", attrs...)
	default:
		attrs = append(attrs,
			"hint", retry+". GitHub allows 60 requests an hour per IP address without a token and 5,000 with a personal access token: if the tool list reaches that limit, give a GitHub token in the settings, under Tools")
		slog.Warn("tools: a job failed because a GitHub read without a token was refused or held back by rate limiting; jobs that need GitHub reads can fail the same way while it lasts", attrs...)
	}
}
