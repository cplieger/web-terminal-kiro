package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/cplieger/forgeapi/v3"
	"github.com/cplieger/go/core/envx"
	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/toolbelt/v3"
)

// githubTokenKeys are the secrets githubToken reads, in gh's own order for
// github.com, each also from the file its _FILE variable names.
var githubTokenKeys = [...]envx.Key{envx.K("GH_TOKEN"), envx.K("GITHUB_TOKEN")}

// githubToken returns the token the tools engine's GitHub API reads carry (a
// tool's releases, release file lists and tags, and the API-version check; never
// a download) and the name of the variable it came from, "" when none gives one.
// passedOver says of each variable that is set and gives no token why, without its
// path: a terminal that does not start for it could not be repaired from inside. The
// bytes are sent as set,
// because GitHub compares them: a value net/http cannot put in a header fails each
// request rather than authenticating as something not configured.
func githubToken() (token masked.Secret, env string, passedOver []error) {
	for _, k := range githubTokenKeys {
		token, ok, err := envx.OptionalSecret(k)
		if err != nil {
			passedOver = append(passedOver, err)
			continue
		}
		if !ok {
			continue
		}
		if _, fromFile, _ := envx.SecretFilePath(k); fromFile {
			return token, k.String() + "_FILE", passedOver
		}
		return token, k.String(), passedOver
	}
	return masked.Secret{}, "", passedOver
}

// openGitHubReader opens the read-only GitHub client that carries token, for
// the tools engine's GitHub API reads, and returns the function that closes
// it. Open sends nothing, because the connection names its forge. The zero
// token returns a nil reader, which the engine replaces with an anonymous
// client of its own, and a close that does nothing. opts are added to the
// client's own, so a test can answer without a network.
func openGitHubReader(ctx context.Context, token masked.Secret, opts ...forgeapi.Option) (toolbelt.ForgeReader, func(), error) {
	if token.IsZero() {
		return nil, func() {}, nil
	}
	opts = append([]forgeapi.Option{forgeapi.WithMutations(false)}, opts...)
	conn := forgeapi.Connection{WebBaseURL: "https://github.com", Family: forgeapi.FamilyGitHub}
	src, err := forgeapi.NewStaticSource(conn, token, opts...)
	if err != nil {
		return nil, nil, err
	}
	conn.Credential = src
	client, err := forgeapi.Open(ctx, conn, opts...)
	if err != nil {
		return nil, nil, err
	}
	return client, client.Close, nil
}

// announceGitHubToken records which variable supplied the GitHub token, never
// its value; env is "" when none did.
func announceGitHubToken(env string) {
	if env != "" {
		slog.Info("tools: GitHub release and tag reads carry a token", "env", env)
		return
	}
	slog.Info("tools: GitHub release and tag reads carry no token; GitHub allows 60 requests an hour per IP address",
		"hint", "set GH_TOKEN, or GH_TOKEN_FILE to a file that holds it, to raise the limit")
}

// forgeLimitReporter turns the engine's forge rate-limit job failures into
// warnings, at most one a minute for each client: the forge library also holds
// reads back to stay within a limit, before or after a refusal, and each held
// read fails its job the same way, so one limit can fail many jobs. The engine
// reports job changes one at a time, so the reporter needs no lock.
type forgeLimitReporter struct {
	// last is when each client's last warning was logged.
	last map[forgeClient]time.Time
	// tokenEnv names the variable the GitHub token came from, "" when none was set.
	tokenEnv string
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

func newForgeLimitReporter(tokenEnv string) *forgeLimitReporter {
	return &forgeLimitReporter{last: map[forgeClient]time.Time{}, tokenEnv: tokenEnv}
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
		attrs = append(attrs, "token_env", r.tokenEnv, "hint", "the limit is the configured token's own; "+retry)
		slog.Warn("tools: a job failed because a GitHub read with the configured token was refused or held back by rate limiting; jobs that need GitHub reads can fail the same way while it lasts", attrs...)
	default:
		attrs = append(attrs,
			"hint", retry+". GitHub allows 60 requests an hour per IP address without a token and 5,000 with a personal access token: if the tool list reaches that limit, set GH_TOKEN (or GITHUB_TOKEN) to a GitHub token in the container environment and recreate the container")
		slog.Warn("tools: a job failed because a GitHub read without a token was refused or held back by rate limiting; jobs that need GitHub reads can fail the same way while it lasts", attrs...)
	}
}
