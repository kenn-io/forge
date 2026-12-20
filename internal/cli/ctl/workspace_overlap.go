package ctl

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/platform"
)

type overlapTarget struct {
	ID     string
	NodeID string
}

func parseOverlapTarget(arg string) (overlapTarget, error) {
	node, id, remote := strings.Cut(arg, "/")
	if !remote {
		node, id = "", arg
	}
	if (remote && !federation.ValidNodeID(node)) || id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\\x00") {
		return overlapTarget{}, errors.New("expected a workspace ID or NODE_ID/ID")
	}
	return overlapTarget{ID: id, NodeID: node}, nil
}

func newWorkspaceOverlapCommand(fetch listFetcher, stdout io.Writer) *cobra.Command {
	var paths []string
	var base string
	cmd := &cobra.Command{
		Use:   "overlap CANDIDATE PEER",
		Short: "Compare live branches and changed paths for two workspace IDs or two NODE_ID/ID pairs",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			candidate, err := parseOverlapTarget(args[0])
			if err != nil {
				return err
			}
			peer, err := parseOverlapTarget(args[1])
			if err != nil {
				return err
			}
			if candidate == peer || (candidate.NodeID == "") != (peer.NodeID == "") {
				return errors.New("use two distinct workspace IDs or two distinct NODE_ID/ID pairs")
			}
			for _, path := range paths {
				if !validOverlapPath(path) {
					return errors.New("--path requires a repository-relative file name without dot segments")
				}
			}
			query := url.Values{"changes": {"true"}}
			if cmd.Flags().Changed("base") {
				if !db.ValidSourceRevision(base) {
					return errors.New("--base requires a full lowercase commit ID")
				}
				query.Set("changes_base", base)
			}
			first, cfg, err := fetchOverlap(cmd.Context(), fetch, candidate, "candidate", query)
			if err != nil {
				return err
			}
			second, _, err := fetchOverlap(cmd.Context(), fetch, peer, "peer", query)
			if err != nil {
				return err
			}
			report := compareWorkspaces(first, second, candidate.NodeID, peer.NodeID, paths, base)
			return encodeStructured(stdout, cfg.output, report)
		},
	}
	cmd.Flags().StringArrayVar(&paths, "path", nil, "proposed candidate file to check against the peer (repeatable)")
	cmd.Flags().StringVar(&base, "base", "", "include committed changes since this common ancestor (full commit ID)")
	return cmd
}

func validOverlapPath(path string) bool {
	if len(path) >= 3 && path[1] == ':' && (path[2] == '/' || path[2] == '\\') {
		return false
	}
	return path != "." && fs.ValidPath(path) && !strings.ContainsRune(path, '\x00') && !strings.HasPrefix(path, "\\")
}

func fetchOverlap(ctx context.Context, fetch listFetcher, target overlapTarget, side string, query url.Values) (generated.WorkspaceResponse, cliConfig, error) {
	path := "/workspaces/" + url.PathEscape(target.ID)
	if target.NodeID != "" {
		path = "/fleet/hosts/" + target.NodeID + path
	}
	cfg, body, err := fetch(ctx, http.MethodGet, path, query, nil)
	var ws generated.WorkspaceResponse
	if err != nil {
		// A proxy error can include its entire response and credentials.
		if status, ok := errors.AsType[apiStatusError](err); ok {
			code, _, _ := strings.Cut(status.Status, " ")
			if number, err := strconv.Atoi(code); err == nil && number >= 100 && number <= 599 {
				return ws, cfg, fmt.Errorf("%s workspace unavailable (HTTP %d)", side, number)
			}
		}
		if ctx.Err() != nil {
			return ws, cfg, ctx.Err()
		}
		return ws, cfg, fmt.Errorf("%s workspace unavailable", side)
	}
	if json.Unmarshal(body, &ws) != nil || ws.ID != target.ID {
		return ws, cfg, fmt.Errorf("invalid %s workspace response", side)
	}
	return ws, cfg, nil
}

type overlapReport struct {
	Candidate  overlapSide `json:"candidate" yaml:"candidate"`
	Peer       overlapSide `json:"peer" yaml:"peer"`
	Scope      string      `json:"scope" yaml:"scope"`
	Base       string      `json:"base,omitempty" yaml:"base,omitempty"`
	Repository string      `json:"repository" yaml:"repository"`
	Branch     string      `json:"branch" yaml:"branch"`
	Observed   *[]string   `json:"observed_overlap,omitzero" yaml:"observed_overlap,omitempty"`
	Planned    *[]string   `json:"planned_overlap,omitzero" yaml:"planned_overlap,omitempty"`
}

type overlapSide struct {
	ID         string         `json:"id" yaml:"id"`
	NodeID     string         `json:"node_id,omitempty" yaml:"node_id,omitempty"`
	ProjectID  string         `json:"project_id,omitempty" yaml:"project_id,omitempty"`
	Repo       map[string]any `json:"repo,omitempty" yaml:"repo,omitempty"`
	Head       string         `json:"head,omitempty" yaml:"head,omitempty"`
	Branch     string         `json:"branch,omitempty" yaml:"branch,omitempty"`
	Detached   bool           `json:"detached,omitzero" yaml:"detached,omitempty"`
	ObservedAt time.Time      `json:"observed_at,omitzero" yaml:"observed_at,omitempty"`
	Reason     string         `json:"reason,omitempty" yaml:"reason,omitempty"`
	BaseReason string         `json:"base_reason,omitempty" yaml:"base_reason,omitempty"`
}

func overlapValue[T any](p *T) T {
	if p != nil {
		return *p
	}
	var zero T
	return zero
}

func overlapEvidence(ws generated.WorkspaceResponse, base string) (overlapSide, platform.RepositoryIdentity, []string) {
	side := overlapSide{ID: ws.ID}
	repo := ws.Repo
	key, err := platform.RepositoryKeyFromWire(overlapValue(repo.PlatformRepoID), overlapValue(repo.BitbucketRepositoryUUID))
	identity := platform.RepositoryIdentity{Provider: repo.Provider, PlatformHost: repo.PlatformHost, Key: key}.Canonical()
	if err == nil && identity.Valid() {
		side.Repo = map[string]any{"provider": identity.Provider, "platform_host": identity.PlatformHost}
		if id, ok := key.ID(); ok {
			side.Repo["platform_repo_id"] = id
		} else if uuid, ok := key.UUID(); ok {
			side.Repo["bitbucket_repository_uuid"] = uuid.String()
		}
	}
	if repo.PlatformHost == "" && repo.PlatformRepoID == nil && repo.BitbucketRepositoryUUID == nil {
		side.ProjectID = overlapValue(ws.ProjectID)
	}
	changes := ws.Changes
	if changes == nil || changes.ObservedAt.IsZero() || !db.ValidSourceRevision(overlapValue(changes.Head)) || changes.Paths == nil || changes.Reason != nil || !allOverlapPathsValid(changes.Paths) {
		side.Reason = "unavailable"
		if changes != nil && overlapValue(changes.Reason) == "not_ready" {
			side.Reason = "not_ready"
		}
		return side, identity, nil
	}
	side.ObservedAt = changes.ObservedAt
	side.Head = overlapValue(changes.Head)
	side.Branch = overlapValue(changes.Branch)
	side.Detached = side.Branch == ""
	paths := changes.Paths
	if base != "" {
		if overlapValue(changes.Base) != base || changes.BaseReason != nil || changes.CommittedPaths == nil || !allOverlapPathsValid(changes.CommittedPaths) {
			side.BaseReason = "base_unavailable"
		} else {
			paths = slices.Concat(paths, changes.CommittedPaths)
		}
	}
	return side, identity, paths
}

func allOverlapPathsValid(paths []string) bool {
	for _, name := range paths {
		if !validOverlapPath(name) {
			return false
		}
	}
	return true
}

func compareWorkspaces(candidate, peer generated.WorkspaceResponse, candidateNode, peerNode string, planned []string, base string) overlapReport {
	a, first, changes := overlapEvidence(candidate, base)
	b, second, other := overlapEvidence(peer, base)
	a.NodeID, b.NodeID = candidateNode, peerNode
	report := overlapReport{Candidate: a, Peer: b, Scope: "worktree", Repository: "unknown", Branch: "unknown", Base: base}
	if base != "" {
		report.Scope = "since_base"
	}
	if !first.Valid() || !second.Valid() {
		// A local project ID is scoped to the owning daemon. It never
		// overrides a missing or inconsistent provider identity.
		if candidateNode != peerNode || a.ProjectID == "" || a.ProjectID != b.ProjectID {
			return report
		}
	} else if first != second {
		report.Repository = "different_repository"
		return report
	}
	report.Repository = "same"
	comparableBranch := func(ws generated.WorkspaceResponse) bool {
		return ws.ItemType != db.WorkspaceItemTypePullRequest || overlapValue(ws.MrHeadRepoKind) == "same_repo"
	}
	if a.Branch != "" && b.Branch != "" && comparableBranch(candidate) && comparableBranch(peer) {
		report.Branch = "different_name"
		if a.Branch == b.Branch {
			report.Branch = "same_name"
		}
	}
	if b.Reason != "" {
		return report
	}
	touched := make(map[string]bool, len(other))
	for _, name := range other {
		touched[name] = true
	}
	intersect := func(paths []string, complete bool) *[]string {
		matches := []string{}
		for _, name := range paths {
			if touched[name] {
				matches = append(matches, name)
			}
		}
		// A partial read can establish a match, never the absence of one.
		if len(matches) == 0 && !complete {
			return nil
		}
		slices.Sort(matches)
		return new(slices.Compact(matches))
	}
	if a.Reason == "" {
		report.Observed = intersect(changes, a.BaseReason == "" && b.BaseReason == "")
	}
	if len(planned) > 0 {
		report.Planned = intersect(planned, b.BaseReason == "")
	}
	return report
}
