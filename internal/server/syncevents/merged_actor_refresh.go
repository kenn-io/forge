package syncevents

import (
	"context"
	"log/slog"
	"uuid"

	"go.kenn.io/forge/internal/activityrelay"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/server/workspaceapi"
)

func (s *Handlers) BroadcastRelayRefresh(ctx context.Context, repoID int64, target string, number int) {
	if target == activityrelay.WorkflowRuns {
		repo, err := s.Db.GetRepoByID(ctx, repoID)
		if err != nil || repo == nil {
			return
		}
		wireID, repositoryUUID, repositoryDID := repo.Key.Wire()
		(*s.Hub).Broadcast(Event{Type: "workflow_runs_changed", Data: struct {
			Provider                string    `json:"provider"`
			PlatformHost            string    `json:"platform_host"`
			PlatformRepoID          int64     `json:"platform_repo_id"`
			BitbucketRepositoryUUID uuid.UUID `json:"bitbucket_repository_uuid,omitzero"`
			TangledRepositoryDID    string    `json:"tangled_repository_did,omitzero"`
		}{repo.Platform, repo.PlatformHost, wireID, repositoryUUID, repositoryDID}})
		return
	}
	// Checks arrive for many pull requests at once and are up to a minute old
	// already, so lists take those at the ordinary pace. An open pull request
	// still shows them at once through pr_detail_refreshed below.
	var change any = struct{}{}
	if target == activityrelay.PullRequest || target == activityrelay.Issue {
		change = ItemChange{Immediate: true}
	}
	(*s.Hub).Broadcast(Event{Type: "data_changed", Data: change})
	if target == activityrelay.PullRequest || target == activityrelay.PullRequestChecks {
		s.BroadcastPRDetailRefresh(ctx, repoID, number)
	}
}

// BroadcastPRDetailRefresh tells clients showing a pull request's detail that
// sync changed it outside a client-requested refresh.
func (s *Handlers) BroadcastPRDetailRefresh(
	ctx context.Context,
	repoID int64,
	number int,
) {
	repo, err := s.Db.GetRepoByID(ctx, repoID)
	if err != nil || repo == nil {
		slog.Warn("load repository for pull request detail refresh",
			"repo_id", repoID, "number", number, "err", err)
		return
	}
	mr, err := s.Db.GetMergeRequestByRepoIDAndNumber(ctx, repoID, number)
	if err != nil || mr == nil {
		slog.Warn("load pull request for detail refresh",
			"repo_id", repoID, "number", number, "err", err)
		return
	}
	(*s.Hub).Broadcast(Event{
		Type: "pr_detail_refreshed",
		Data: workspaceapi.PRDetailRefreshedPayload{
			Provider:     repo.Platform,
			PlatformHost: repo.PlatformHost,
			RepoPath:     repo.RepoPath,
			Owner:        repo.Owner,
			Name:         repo.Name,
			Number:       number,
			HeadSHA:      mr.PlatformHeadSHA,
			SyncedAt:     itemapi.FormatUTCRFC3339((*s.Now)().UTC()),
			Warnings:     []string{},
		},
	})
}
