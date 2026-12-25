package tokenauth

import (
	"fmt"
	"slices"
	"strings"

	"go.kenn.io/kit/secretref"
)

type SourceKind string

const (
	SourceKindEnv          SourceKind = "env"
	SourceKindBitbucketEnv SourceKind = "bitbucket_env"
	SourceKindFile         SourceKind = "file"
	SourceKindGitHubCLI    SourceKind = "github_cli"
	SourceKindGitHubApp    SourceKind = "github_app"
	// SourceKindGitLabCLI reads the token the glab CLI stores for Host.
	SourceKindGitLabCLI SourceKind = "gitlab_cli"
	// SourceKindForgejoCLI reads the token the fj (forgejo-cli) CLI stores
	// for Host. Forgejo and Gitea hosts share it: fj speaks to both.
	SourceKindForgejoCLI SourceKind = "forgejo_cli"
	// SourceKindAnonymous resolves to an empty token without an error. It is
	// for providers Forge reads without credentials.
	SourceKindAnonymous SourceKind = "anonymous"
)

// IsCLI reports whether kind resolves through a locally authenticated
// provider CLI rather than declared config. CLI candidates are host-scoped
// and never count as configured credentials.
func (k SourceKind) IsCLI() bool {
	switch k {
	case SourceKindGitHubCLI, SourceKindGitLabCLI, SourceKindForgejoCLI:
		return true
	default:
		return false
	}
}

type Key struct {
	Platform string
	Host     string
	Scope    string
}

func (k Key) String() string {
	return strings.Join([]string{k.Platform, k.Host, k.Scope}, "\x00")
}

// clonePlatform is the synthetic Key.Platform under which a host's git
// clone/fetch credential is registered. Git transport auth is host-scoped
// rather than provider-scoped — every provider sharing a host must present
// the same canonical credential chain — so clone auth holds one dedicated
// source per host instead of borrowing whichever provider source startup
// iteration yielded first.
const clonePlatform = "git-clone"

// CloneKey returns the SourceSet key holding host's git clone/fetch
// credential. It never collides with provider keys: clonePlatform is not a
// platform kind.
func CloneKey(host string) Key {
	return Key{Platform: clonePlatform, Host: host}
}

type Candidate struct {
	Kind     SourceKind
	EnvName  string
	FilePath string
	Host     string

	// GitHub App installation token minting (SourceKindGitHubApp).
	// Host carries the platform host. FilePath or Credential, a systemd
	// credential name, holds the private key.
	Credential     string
	AppID          int64
	InstallationID int64
	// InstallationAccount is the GitHub owner/org account the
	// installation belongs to. App candidates are only valid for
	// requests scoped to this owner.
	InstallationAccount string
}

// SecretRef names the file or systemd credential that holds the secret.
func (c Candidate) SecretRef() secretref.Ref {
	return secretref.Ref{File: c.FilePath, Credential: c.Credential}
}

func (c Candidate) SafeString() string {
	switch c.Kind {
	case SourceKindBitbucketEnv:
		return "bitbucket_env:" + c.Host
	case SourceKindEnv:
		return "env:" + c.EnvName
	case SourceKindFile:
		return "file:" + c.FilePath
	case SourceKindGitHubCLI, SourceKindGitLabCLI, SourceKindForgejoCLI:
		return fmt.Sprintf("%s:%s", c.Kind, c.Host)
	case SourceKindGitHubApp:
		if c.InstallationAccount != "" {
			return fmt.Sprintf("github_app:%d@%s/%s", c.AppID, c.Host, c.InstallationAccount)
		}
		return fmt.Sprintf("github_app:%d@%s", c.AppID, c.Host)
	default:
		return string(c.Kind)
	}
}

// DisplayString is SafeString without local file paths, for errors and logs.
// SafeString keeps the path because it also tells sources apart.
func (c Candidate) DisplayString() string {
	if c.Kind == SourceKindFile {
		return string(SourceKindFile)
	}
	return c.SafeString()
}

type Descriptor struct {
	Key        Key
	Candidates []Candidate
}

// Anonymous reports whether the chain resolves without any credential.
func (d Descriptor) Anonymous() bool {
	return len(d.Candidates) == 1 && d.Candidates[0].Kind == SourceKindAnonymous
}

func (d Descriptor) EqualSource(other Descriptor) bool {
	return d.Key == other.Key &&
		slices.Equal(
			canonicalCandidates(d.Candidates),
			canonicalCandidates(other.Candidates),
		)
}

func (d Descriptor) SafeString() string {
	return joinCandidateStrings(d.Candidates, Candidate.SafeString)
}

// DisplayString is SafeString without local file paths, for errors and logs.
func (d Descriptor) DisplayString() string {
	return joinCandidateStrings(d.Candidates, Candidate.DisplayString)
}

// HasActiveGitHubApp reports whether this chain resolves reads through
// a GitHub App installation token. Consumers use it to decide
// split-credential behavior (separate write credential, viewer
// permission overlays); deriving it from the descriptor rather than
// static config keeps the answer correct when a reload re-points the
// chain or when repo-level overrides exclude the app candidate.
func (d Descriptor) HasActiveGitHubApp() bool {
	for _, candidate := range d.Candidates {
		if candidate.Kind == SourceKindGitHubApp && candidate.InstallationID != 0 {
			return true
		}
	}
	return false
}

// HasActiveGitHubAppForOwner reports whether reads for owner resolve
// through a GitHub App installation token. It mirrors the owner scoping
// in app-token resolution (see githubAppToken): an installed app
// candidate applies when it is unscoped (no installation account, so it
// serves every owner) or its installation account matches owner. Gate
// installation-token-only endpoints on this rather than
// HasActiveGitHubApp so a PAT-backed owner sharing a host with another
// owner's app is not routed to an endpoint its credential cannot use.
func (d Descriptor) HasActiveGitHubAppForOwner(owner string) bool {
	owner = strings.TrimSpace(owner)
	for _, candidate := range d.Candidates {
		if candidate.Kind != SourceKindGitHubApp || candidate.InstallationID == 0 {
			continue
		}
		if candidate.InstallationAccount == "" {
			return true
		}
		if owner != "" && strings.EqualFold(owner, candidate.InstallationAccount) {
			return true
		}
	}
	return false
}

// CanonicalSourceString returns a stable identifier for the descriptor's
// resolution chain with duplicate and field-redundant candidates removed.
// Two descriptors that resolve from the same ordered sources produce the same
// string even when their raw candidate lists differ — for example a repo-level
// override that repeats the platform fallback (env:SHARED -> env:SHARED)
// matches a provider that lists env:SHARED once. Same-host clone-token
// validation compares this; SafeString keeps the raw chain for human-readable
// error messages.
func (d Descriptor) CanonicalSourceString() string {
	return joinCandidateStrings(canonicalCandidates(d.Candidates), Candidate.SafeString)
}

func joinCandidateStrings(candidates []Candidate, format func(Candidate) string) string {
	if len(candidates) == 0 {
		return "none"
	}
	var out strings.Builder
	out.WriteString(format(candidates[0]))
	for _, c := range candidates[1:] {
		out.WriteString(" -> ")
		out.WriteString(format(c))
	}
	return out.String()
}

func canonicalCandidates(candidates []Candidate) []Candidate {
	out := make([]Candidate, 0, len(candidates))
	seen := make(map[Candidate]struct{}, len(candidates))
	for _, candidate := range candidates {
		candidate = canonicalCandidate(candidate)
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		out = append(out, candidate)
	}
	return out
}

func canonicalCandidate(candidate Candidate) Candidate {
	switch candidate.Kind {
	case SourceKindBitbucketEnv:
		return Candidate{Kind: candidate.Kind, Host: candidate.Host}
	case SourceKindEnv:
		return Candidate{Kind: candidate.Kind, EnvName: candidate.EnvName}
	case SourceKindFile:
		return Candidate{Kind: candidate.Kind, FilePath: candidate.FilePath}
	case SourceKindGitHubCLI, SourceKindGitLabCLI, SourceKindForgejoCLI:
		return Candidate{Kind: candidate.Kind, Host: candidate.Host}
	case SourceKindGitHubApp:
		return Candidate{
			Kind:                candidate.Kind,
			Host:                candidate.Host,
			FilePath:            candidate.FilePath,
			Credential:          candidate.Credential,
			AppID:               candidate.AppID,
			InstallationID:      candidate.InstallationID,
			InstallationAccount: candidate.InstallationAccount,
		}
	default:
		return candidate
	}
}
