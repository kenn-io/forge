package agentevents

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"
	"uuid"

	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/platform"
)

// Failure is cached evidence for one open pull request at one revision.
type Failure struct {
	Repo         platform.RepositoryIdentity `json:"repo"`
	Number       int64                       `json:"number"`
	HeadSHA      string                      `json:"head_sha"`
	CIObservedAt time.Time                   `json:"ci_observed_at"`
}

func possibleStall(s Session, now time.Time, after time.Duration) bool {
	return after > 0 && s.State == "working" && !s.UpdatedAt.IsZero() && now.Sub(s.UpdatedAt) >= after
}

func identity(repo generated.RepoRefResponse) platform.RepositoryIdentity {
	var id int64
	if repo.PlatformRepoID != nil {
		id = *repo.PlatformRepoID
	}
	var keyUUID uuid.UUID
	if repo.BitbucketRepositoryUUID != nil {
		keyUUID = *repo.BitbucketRepositoryUUID
	}
	key, err := platform.RepositoryKeyFromWire(id, keyUUID)
	if err != nil {
		return platform.RepositoryIdentity{}
	}
	return platform.RepositoryIdentity{Provider: repo.Provider, PlatformHost: repo.PlatformHost, Key: key}.Canonical()
}

type pullKey struct {
	repo   platform.RepositoryIdentity
	number int64
}

// Resolve only visible workspace links, including implicit associations.
// A route can move between reads, so check the stable key on the result.
func readFailures(ctx context.Context, client *apiclient.Client, id string) ([]Failure, *readProblem) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	response, err := client.HTTP.ListWorkspaceTargetsWithResponse(ctx, &generated.ListWorkspaceTargetsRequestOptions{
		PathParams: &generated.ListWorkspaceTargetsPath{ID: id},
	})
	if response == nil {
		return nil, failedRead("ci", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, unavailable("ci", response.StatusCode)
	}
	invalid := &readProblem{Unknown: Unknown{Component: "ci", Code: "invalid"}}
	if err != nil || response.JSON200 == nil || response.JSON200.Targets == nil {
		return nil, invalid
	}
	seen := make(map[pullKey]bool)
	var failures []Failure
	var problem *readProblem
	for _, target := range response.JSON200.Targets {
		if target.Type != generated.WorkspaceTargetTypePr {
			continue
		}
		if target.Unavailable {
			problem = moreSevere(problem, unavailable("ci", 0))
			continue
		}
		if target.Repo == nil || target.Number <= 0 {
			problem = moreSevere(problem, invalid)
			continue
		}
		key := pullKey{identity(*target.Repo), target.Number}
		if !key.repo.Valid() || strings.TrimSpace(target.Repo.RepoPath) == "" || strings.ContainsAny(target.Repo.RepoPath, ",|") {
			problem = moreSevere(problem, invalid)
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		failure, issue := readFailure(ctx, client, key, target.Repo.RepoPath)
		if issue != nil {
			if issue.denied() {
				return nil, issue
			}
			problem = moreSevere(problem, issue)
		} else if failure != nil {
			failures = append(failures, *failure)
		}
	}
	slices.SortFunc(failures, func(a, b Failure) int {
		return cmp.Or(strings.Compare(a.Repo.Provider, b.Repo.Provider),
			strings.Compare(a.Repo.PlatformHost, b.Repo.PlatformHost),
			strings.Compare(a.Repo.Key.String(), b.Repo.Key.String()), cmp.Compare(a.Number, b.Number))
	})
	return failures, problem
}

func readFailure(ctx context.Context, client *apiclient.Client, key pullKey, path string) (*Failure, *readProblem) {
	route := key.repo.Provider + "|" + key.repo.PlatformHost + "/" + path
	response, err := client.HTTP.ListPullsWithResponse(ctx, &generated.ListPullsRequestOptions{
		Query: &generated.ListPullsQuery{Repo: &route, Numbers: []int64{key.number}, State: new("open"), Attributes: new("failed_ci")},
	})
	if response == nil {
		return nil, failedRead("ci", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, unavailable("ci", response.StatusCode)
	}
	invalid := &readProblem{Unknown: Unknown{Component: "ci", Code: "invalid"}}
	if err != nil || response.JSON200 == nil || *response.JSON200 == nil {
		return nil, invalid
	}
	pulls := *response.JSON200
	if len(pulls) == 0 {
		return nil, nil
	}
	if len(pulls) != 1 {
		return nil, &readProblem{Unknown: Unknown{Component: "ci", Code: "ambiguous"}}
	}
	p := pulls[0]
	if p.Number != key.number || p.State != generated.MergeRequestResponseStateOpen || identity(p.Repo) != key.repo ||
		p.PlatformHeadSha == nil || !gitclone.IsFullHexSHA(*p.PlatformHeadSha) || p.CiObservedAt == nil || p.CiObservedAt.IsZero() {
		return nil, invalid
	}
	return &Failure{Repo: key.repo, Number: key.number, HeadSHA: *p.PlatformHeadSha, CIObservedAt: p.CiObservedAt.UTC()}, nil
}
