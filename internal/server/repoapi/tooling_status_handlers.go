package repoapi

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/config"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/tokenauth"
)

// toolingProbeTimeout bounds each probe subprocess. A hung credential
// helper inside `gh api user` must not stall the status response.
const toolingProbeTimeout = 3 * time.Second

// toolingStatusCacheTTL is how long an assembled status is served
// without re-probing. Tool availability and auth state change rarely
// (an install or `gh auth login`), so a short TTL keeps the UI fresh
// enough while absorbing refresh bursts.
const toolingStatusCacheTTL = 30 * time.Second

type toolingGitStatus struct {
	Available bool   `json:"available"`
	Version   string `json:"version,omitempty"`
}

// toolingCLIStatus reports a platform CLI (gh, glab): availability,
// authentication against the probed platform host, and the
// authenticated login when resolvable.
type toolingCLIStatus struct {
	Available     bool   `json:"available"`
	Authenticated bool   `json:"authenticated"`
	User          string `json:"user,omitempty"`
	Host          string `json:"host,omitempty"`
}

type toolingTokenStatus struct {
	Env    string `json:"env,omitempty"`
	Source string `json:"source,omitempty"`
	Ready  bool   `json:"ready"`
}

type ToolingStatusBody struct {
	GitHubToken *toolingTokenStatus `json:"github_token,omitempty"`
	Git         toolingGitStatus    `json:"git"`
	Gh          toolingCLIStatus    `json:"gh"`
	Glab        toolingCLIStatus    `json:"glab"`
}

type toolingStatusOutput struct {
	Body ToolingStatusBody
}

// toolingRunner runs one probe command and returns its stdout.
// Injectable so tests can simulate availability and auth states
// without real binaries on PATH.
type ToolingRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

func defaultToolingRunner(
	ctx context.Context, name string, args ...string,
) ([]byte, error) {
	cmd := procutil.CommandContext(ctx, name, args...)
	return procutil.Output(ctx, cmd, "tooling status probe")
}

// toolingStatusCache memoizes the assembled status for a short TTL.
type ToolingStatusCache struct {
	mu      sync.Mutex
	body    *ToolingStatusBody
	probedA time.Time
}

// Invalidate causes the next request to probe the current credentials.
func (c *ToolingStatusCache) Invalidate() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.body = nil
}

type toolingStatusInput struct {
	Refresh bool `query:"refresh" doc:"Probe again instead of serving a status cached in the last 30 seconds"`
}

func (s *Handlers) GetToolingStatus(
	ctx context.Context, input *toolingStatusInput,
) (*toolingStatusOutput, error) {
	out := &toolingStatusOutput{}
	out.Body = s.toolingStatusCached(ctx, input.Refresh)
	return out, nil
}

// toolingStatusCached returns the cached status when fresh, probing
// otherwise or when force is set, since the server can't see a terminal
// `gh auth login`. The probe runs under the cache lock: concurrent
// unforced requests coalesce into one subprocess sweep instead of racing.
func (s *Handlers) toolingStatusCached(ctx context.Context, force bool) ToolingStatusBody {
	c := s.ToolingStatus
	c.mu.Lock()
	defer c.mu.Unlock()
	now := (*s.Now)()
	if !force && c.body != nil && now.Sub(c.probedA) < toolingStatusCacheTTL {
		return *c.body
	}
	body := s.probeToolingStatus(ctx)
	c.body = &body
	c.probedA = now
	return body
}

func (s *Handlers) probeToolingStatus(ctx context.Context) ToolingStatusBody {
	run := (*s.ToolingRun)
	if run == nil {
		run = defaultToolingRunner
	}
	githubHost, gitlabHost := s.toolingPlatformHosts()
	// Each tool's probes are serial, but the three tools are independent.
	var body ToolingStatusBody
	var probes sync.WaitGroup
	probes.Go(func() { body.Git = probeToolingGit(ctx, run) })
	probes.Go(func() {
		body.Gh = probeToolingCLI(ctx, run, "gh", githubHost,
			func(ctx context.Context) bool {
				_, err := runToolingProbe(ctx, run,
					"gh", "auth", "token", "--hostname", githubHost)
				return err == nil
			},
			func(ctx context.Context) string {
				out, err := runToolingProbe(ctx, run,
					"gh", "api", "user",
					"--hostname", githubHost, "--jq", ".login")
				if err != nil {
					return ""
				}
				return strings.TrimSpace(string(out))
			},
		)
	})
	probes.Go(func() {
		body.Glab = probeToolingCLI(ctx, run, "glab", gitlabHost,
			func(ctx context.Context) bool {
				_, err := runToolingProbe(ctx, run,
					"glab", "auth", "status", "--hostname", gitlabHost)
				return err == nil
			},
			func(ctx context.Context) string {
				out, err := runToolingProbe(ctx, run,
					"glab", "api", "user", "--hostname", gitlabHost)
				if err != nil {
					return ""
				}
				var user struct {
					Username string `json:"username"`
				}
				if json.Unmarshal(out, &user) != nil {
					return ""
				}
				return user.Username
			},
		)
	})
	probes.Go(func() {
		status, source, host := s.githubHostToken(ctx, githubHost)
		body.GitHubToken = status
		if status == nil || status.Source == "" {
			return
		}
		probeCtx, cancel := context.WithTimeout(ctx, toolingProbeTimeout)
		defer cancel()
		client, err := s.githubClient(source, host)
		if err == nil {
			_, err = client.GetUser(probeCtx, "")
		}
		status.Ready = err == nil
	})
	probes.Wait()
	return body
}

// githubHostToken uses the active unscoped host source. Pending config can
// differ until restart when a reload changes GitHub App topology.
func (s *Handlers) githubHostToken(ctx context.Context, host string) (*toolingTokenStatus, tokenauth.Source, string) {
	if s.Syncer == nil || *s.Syncer == nil || s.TokenSources == nil || *s.TokenSources == nil {
		return nil, nil, ""
	}
	host, err := config.NormalizePlatformHost("github", host)
	if err != nil {
		return nil, nil, ""
	}
	live, ok := (*s.TokenSources).Get(tokenauth.Key{Platform: "github", Host: host})
	if !ok || live == nil {
		return nil, nil, ""
	}
	desc := live.Descriptor()
	var status *toolingTokenStatus
	for _, candidate := range desc.Candidates {
		if candidate.Kind != tokenauth.SourceKindEnv && candidate.Kind != tokenauth.SourceKindFile {
			continue
		}
		if status == nil {
			status = &toolingTokenStatus{}
		}
		if candidate.Kind == tokenauth.SourceKindEnv && status.Env == "" {
			status.Env = candidate.EnvName
		}
	}
	if status == nil {
		return nil, nil, ""
	}
	source := tokenauth.NewManagedSource(desc, tokenauth.Options{})
	_, candidate, _ := source.Resolve(ctx)
	if candidate.Kind == tokenauth.SourceKindEnv || candidate.Kind == tokenauth.SourceKindFile {
		status.Source = cmp.Or(candidate.EnvName, candidate.FilePath)
	}
	return status, source, host
}

func (s *Handlers) githubClient(source tokenauth.Source, host string) (ghclient.Client, error) {
	if *s.NewGitHubClient != nil {
		return (*s.NewGitHubClient)(source, host)
	}
	return ghclient.NewClient(source, host, nil, nil)
}

// toolingPlatformHosts picks the platform host each CLI is probed
// against: the first configured repo or [[platforms]] entry for the
// provider, falling back to the provider's public host. Self-hosted
// and GHE deployments are probed where the user actually
// authenticates instead of a hardcoded public host.
func (s *Handlers) toolingPlatformHosts() (githubHost, gitlabHost string) {
	githubHost = "github.com"
	gitlabHost = "gitlab.com"

	// Config reloads mutate Repos/Platforms under cfgMu, so the
	// whole walk stays inside the lock.
	s.CfgMu.Lock()
	defer s.CfgMu.Unlock()
	cfg := (*s.Cfg)
	if cfg == nil {
		return githubHost, gitlabHost
	}
	if cfg.DefaultPlatformHost != "" {
		githubHost = cfg.DefaultPlatformHost
	}
	pick := func(platform, fallback string) string {
		for _, repo := range cfg.Repos {
			if repo.PlatformOrDefault() == platform &&
				repo.PlatformHostOrDefault() != "" {
				return repo.PlatformHostOrDefault()
			}
		}
		for _, p := range cfg.Platforms {
			if p.Type == platform && p.Host != "" {
				return p.Host
			}
		}
		return fallback
	}
	return pick("github", githubHost), pick("gitlab", gitlabHost)
}

// runToolingProbe wraps one probe command in the per-command timeout
// so a stalled subprocess cannot stall the sweep; the caller's
// context still propagates cancellation.
func runToolingProbe(
	ctx context.Context, run ToolingRunner, name string, args ...string,
) ([]byte, error) {
	probeCtx, cancel := context.WithTimeout(ctx, toolingProbeTimeout)
	defer cancel()
	return run(probeCtx, name, args...)
}

func probeToolingGit(ctx context.Context, run ToolingRunner) toolingGitStatus {
	out, err := runToolingProbe(ctx, run, "git", "--version")
	if err != nil {
		return toolingGitStatus{}
	}
	return toolingGitStatus{
		Available: true,
		Version:   parseToolingGitVersion(string(out)),
	}
}

// parseToolingGitVersion extracts the X.Y.Z portion of
// "git version X.Y.Z (...)", returning "" on unexpected output.
func parseToolingGitVersion(out string) string {
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) < 3 || fields[0] != "git" || fields[1] != "version" {
		return ""
	}
	return fields[2]
}

// probeToolingCLI probes one platform CLI: availability via
// `<cli> --version`, then authentication and the authenticated user
// only when available. The user lookup is best-effort — a failure
// leaves the user empty without flipping authenticated.
func probeToolingCLI(
	ctx context.Context,
	run ToolingRunner,
	cli string,
	host string,
	authenticated func(context.Context) bool,
	user func(context.Context) string,
) toolingCLIStatus {
	if _, err := runToolingProbe(ctx, run, cli, "--version"); err != nil {
		return toolingCLIStatus{Host: host}
	}
	status := toolingCLIStatus{Available: true, Host: host}
	if !authenticated(ctx) {
		return status
	}
	status.Authenticated = true
	status.User = user(ctx)
	return status
}
