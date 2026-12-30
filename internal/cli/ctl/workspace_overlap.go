package ctl

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/apiclient/generated"
)

func newWorkspaceOverlapCommand(fetch listFetcher, stdout io.Writer) *cobra.Command {
	var paths []string
	cmd := &cobra.Command{
		Use:   "overlap CANDIDATE PEER",
		Short: "Compare the live changed paths of two workspaces",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] == args[1] {
				return errors.New("use two distinct workspace IDs")
			}
			for _, path := range paths {
				if path == "." || !fs.ValidPath(path) || filepath.IsAbs(path) {
					return fmt.Errorf("--path %q must be a repository-relative file name without dot segments", path)
				}
			}
			var cfg cliConfig
			var workspaces [2]generated.WorkspaceResponse
			for i, id := range args {
				var body []byte
				var err error
				cfg, body, err = fetch(cmd.Context(), http.MethodGet, "/workspaces/"+url.PathEscape(id), url.Values{"changes": {"true"}}, nil)
				if err == nil {
					err = json.Unmarshal(body, &workspaces[i])
				}
				if err != nil {
					return fmt.Errorf("read workspace %s: %w", id, err)
				}
			}
			return encodeStructured(stdout, cfg.output, compareWorkspaces(workspaces[0], workspaces[1], paths))
		},
	}
	cmd.Flags().StringArrayVar(&paths, "path", nil, "proposed candidate file to check against the peer (repeatable)")
	return cmd
}

type overlapReport struct {
	Candidate  overlapSide `json:"candidate" yaml:"candidate"`
	Peer       overlapSide `json:"peer" yaml:"peer"`
	Repository string      `json:"repository" yaml:"repository"`
	Observed   *[]string   `json:"observed_overlap,omitzero" yaml:"observed_overlap,omitempty"`
	Planned    *[]string   `json:"planned_overlap,omitzero" yaml:"planned_overlap,omitempty"`
}

type overlapSide struct {
	ID         string          `json:"id" yaml:"id"`
	ProjectID  string          `json:"project_id,omitempty" yaml:"project_id,omitempty"`
	Repo       overlapIdentity `json:"repo,omitzero" yaml:"repo,omitempty"`
	Head       string          `json:"head,omitempty" yaml:"head,omitempty"`
	Branch     string          `json:"branch,omitempty" yaml:"branch,omitempty"`
	Detached   bool            `json:"detached,omitzero" yaml:"detached,omitempty"`
	ObservedAt time.Time       `json:"observed_at,omitzero" yaml:"observed_at,omitempty"`
	Reason     string          `json:"reason,omitempty" yaml:"reason,omitempty"`
}

// overlapIdentity is the provider's stable identity. Owner and name are left out
// because a rename or a reused route changes them.
type overlapIdentity struct {
	Provider                string `json:"provider" yaml:"provider"`
	PlatformHost            string `json:"platform_host" yaml:"platform_host"`
	PlatformRepoID          int64  `json:"platform_repo_id,omitzero" yaml:"platform_repo_id,omitempty"`
	BitbucketRepositoryUUID string `json:"bitbucket_repository_uuid,omitempty" yaml:"bitbucket_repository_uuid,omitempty"`
	TangledRepositoryDID    string `json:"tangled_repository_did,omitempty" yaml:"tangled_repository_did,omitempty"`
}

func overlapValue[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}

func newOverlapSide(ws generated.WorkspaceResponse) overlapSide {
	side := overlapSide{ID: ws.ID, ProjectID: overlapValue(ws.ProjectID)}
	repo := overlapIdentity{Provider: ws.Repo.Provider, PlatformHost: ws.Repo.PlatformHost, PlatformRepoID: overlapValue(ws.Repo.PlatformRepoID)}
	if uuid := ws.Repo.BitbucketRepositoryUUID; uuid != nil {
		repo.BitbucketRepositoryUUID = uuid.String()
	}
	repo.TangledRepositoryDID = overlapValue(ws.Repo.TangledRepositoryDid)
	if repo.PlatformRepoID != 0 || repo.BitbucketRepositoryUUID != "" || repo.TangledRepositoryDID != "" {
		side.Repo = repo
	}
	if ws.Changes == nil {
		side.Reason = "unavailable"
		return side
	}
	side.ObservedAt = ws.Changes.ObservedAt
	side.Reason = overlapValue(ws.Changes.Reason)
	side.Head = overlapValue(ws.Changes.Head)
	side.Branch = overlapValue(ws.Changes.Branch)
	side.Detached = side.Reason == "" && side.Branch == ""
	return side
}

func compareWorkspaces(candidate, peer generated.WorkspaceResponse, planned []string) overlapReport {
	a, b := newOverlapSide(candidate), newOverlapSide(peer)
	report := overlapReport{Candidate: a, Peer: b, Repository: "unknown"}
	switch {
	case a.Repo != overlapIdentity{} && b.Repo != overlapIdentity{}:
		if a.Repo != b.Repo {
			report.Repository = "different_repository"
			return report
		}
	case a.ProjectID == "" || a.ProjectID != b.ProjectID:
		return report
	}
	report.Repository = "same"
	if b.Reason != "" {
		return report
	}
	if a.Reason == "" {
		report.Observed = sharedPaths(candidate.Changes.Paths, peer.Changes.Paths)
	}
	if len(planned) > 0 {
		report.Planned = sharedPaths(planned, peer.Changes.Paths)
	}
	return report
}

func sharedPaths(paths, peer []string) *[]string {
	touched := make(map[string]bool, len(peer))
	for _, name := range peer {
		touched[name] = true
	}
	shared := []string{}
	for _, name := range paths {
		if touched[name] {
			shared = append(shared, name)
		}
	}
	slices.Sort(shared)
	return new(slices.Compact(shared))
}
