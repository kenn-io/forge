package workspaceapi

import (
	"context"
	"strconv"
	"time"

	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/workspace/prmonitor"
	"go.kenn.io/forge/platform"
)

type workspacePushedHeadChangedPayload struct {
	WorkspaceID  string `json:"workspace_id"`
	Provider     string `json:"provider"`
	PlatformHost string `json:"platform_host"`
	RepoPath     string `json:"repo_path"`
	Owner        string `json:"owner"`
	Name         string `json:"name"`
	Number       int    `json:"number"`
	OldSHA       string `json:"old_sha"`
	NewSHA       string `json:"new_sha"`
	Remote       string `json:"remote"`
	Branch       string `json:"branch"`
	TrackingRef  string `json:"tracking_ref"`
	ObservedAt   string `json:"observed_at"`
}

// WorkspacePushedHeadChangedPayload is the observer's stable event DTO.
type WorkspacePushedHeadChangedPayload = workspacePushedHeadChangedPayload

type workspacePRAssociatedPayload struct {
	WorkspaceID  string `json:"workspace_id"`
	Provider     string `json:"provider"`
	PlatformHost string `json:"platform_host"`
	RepoPath     string `json:"repo_path"`
	Owner        string `json:"owner"`
	Name         string `json:"name"`
	IssueNumber  int    `json:"issue_number"`
	PRNumber     int    `json:"pr_number"`
	AssociatedAt string `json:"associated_at"`
}

type workspacePRRefreshQueuedPayload struct {
	WorkspaceID  string `json:"workspace_id"`
	Provider     string `json:"provider"`
	PlatformHost string `json:"platform_host"`
	RepoPath     string `json:"repo_path"`
	Owner        string `json:"owner"`
	Name         string `json:"name"`
	Number       int    `json:"number"`
	HeadSHA      string `json:"head_sha"`
	Priority     string `json:"priority"`
	QueuedAt     string `json:"queued_at"`
}

type prDetailRefreshedPayload struct {
	Provider     string   `json:"provider"`
	PlatformHost string   `json:"platform_host"`
	RepoPath     string   `json:"repo_path"`
	Owner        string   `json:"owner"`
	Name         string   `json:"name"`
	Number       int      `json:"number"`
	HeadSHA      string   `json:"head_sha"`
	SyncedAt     string   `json:"synced_at"`
	Warnings     []string `json:"warnings"`
}

// PRDetailRefreshedPayload is shared with pull-request event producers.
type PRDetailRefreshedPayload = prDetailRefreshedPayload

type prCIRefreshQueuedPayload struct {
	Provider     string `json:"provider"`
	PlatformHost string `json:"platform_host"`
	RepoPath     string `json:"repo_path"`
	Owner        string `json:"owner"`
	Name         string `json:"name"`
	Number       int    `json:"number"`
	HeadSHA      string `json:"head_sha"`
	Priority     string `json:"priority"`
	QueuedAt     string `json:"queued_at"`
}

type prCIRefreshedPayload struct {
	Provider     string   `json:"provider"`
	PlatformHost string   `json:"platform_host"`
	RepoPath     string   `json:"repo_path"`
	Owner        string   `json:"owner"`
	Name         string   `json:"name"`
	Number       int      `json:"number"`
	HeadSHA      string   `json:"head_sha"`
	RefreshedAt  string   `json:"refreshed_at"`
	Warnings     []string `json:"warnings"`
}

// PRCIRefreshedPayload is shared with the deferred-merge event producer.
type PRCIRefreshedPayload = prCIRefreshedPayload

func (s *Handler) enqueueWorkspacePushedHeadRefresh(ctx context.Context, change prmonitor.PushedHeadUpdate) bool {
	if s.syncer == nil {
		return false
	}
	repo, mr := s.lookupPushedHeadMR(ctx, change)
	if repo == nil || mr == nil {
		return false
	}
	key := pushedHeadPRKey(change)
	attrs := []any{
		"type", "pr",
		"provider", string(change.Provider),
		"platform_host", change.PlatformHost,
		"repo_path", change.RepoPath,
		"owner", change.Owner,
		"name", change.Name,
		"number", change.Number,
	}
	queuedAt := s.now().UTC()
	started := s.enqueueDetailSyncWithCompletion(
		key,
		attrs,
		*repo, change.Number,
		func(ctx context.Context) error {
			repo, mr := s.lookupPushedHeadMR(ctx, change)
			if repo == nil || mr == nil {
				return nil
			}
			return s.syncer.SyncMRForRepository(
				ctx,
				pushedHeadRepoRef(*repo),
				repo.ID,
				change.Number,
			)
		},
		func(ctx context.Context) {
			_, mr := s.lookupPushedHeadMR(ctx, change)
			if mr == nil {
				return
			}
			if s.workspacePushedHeadObserver != nil {
				s.workspacePushedHeadObserver.MarkRefreshSucceeded(change, s.now().UTC())
			}
			s.broadcastPRDetailRefreshed(ctx, change)
			s.maybeEnqueuePushedHeadCIRefresh(ctx, change)
			s.maybeSchedulePushedHeadMergeableRecheck(change, mr)
		},
	)
	if !started {
		return false
	}
	if s.workspacePushedHeadObserver != nil {
		s.workspacePushedHeadObserver.MarkRefreshEnqueued(change, queuedAt)
	}
	s.hub.Broadcast(Event{
		Type: "workspace_pr_refresh_queued",
		Data: workspacePRRefreshQueuedPayload{
			WorkspaceID:  change.WorkspaceID,
			Provider:     string(change.Provider),
			PlatformHost: change.PlatformHost,
			RepoPath:     change.RepoPath,
			Owner:        change.Owner,
			Name:         change.Name,
			Number:       change.Number,
			HeadSHA:      change.NewSHA,
			Priority:     "high",
			QueuedAt:     formatUTCRFC3339(queuedAt),
		},
	})
	return true
}

func (s *Handler) broadcastPRDetailRefreshed(ctx context.Context, change prmonitor.PushedHeadUpdate) {
	repo, mr := s.lookupPushedHeadMR(ctx, change)
	headSHA := change.NewSHA
	if mr != nil && mr.PlatformHeadSHA != "" {
		headSHA = mr.PlatformHeadSHA
	}
	payload := prDetailRefreshedPayload{
		Provider:     string(change.Provider),
		PlatformHost: change.PlatformHost,
		RepoPath:     change.RepoPath,
		Owner:        change.Owner,
		Name:         change.Name,
		Number:       change.Number,
		HeadSHA:      headSHA,
		SyncedAt:     formatUTCRFC3339(s.now().UTC()),
		Warnings:     []string{},
	}
	if repo != nil {
		payload.Provider = repo.Platform
		payload.PlatformHost = repo.PlatformHost
		payload.RepoPath = repo.RepoPath
		payload.Owner = repo.Owner
		payload.Name = repo.Name
	}
	s.hub.Broadcast(Event{Type: "pr_detail_refreshed", Data: payload})
}

func (s *Handler) maybeEnqueuePushedHeadCIRefresh(ctx context.Context, change prmonitor.PushedHeadUpdate) {
	if s.syncer == nil {
		return
	}
	repo, mr := s.lookupPushedHeadMR(ctx, change)
	if repo == nil || mr == nil || !pushedHeadMRNeedsCIRefresh(mr.CIStatus, mr.CIHadPending, mr.WorkflowApprovalRequired) {
		return
	}
	headSHA := mr.PlatformHeadSHA
	if headSHA == "" {
		headSHA = change.NewSHA
	}
	queuedAt := s.now().UTC()
	key := "pr-ci:" + strconv.FormatInt(change.RepoID, 10) + "#" + strconv.Itoa(change.Number)
	started := s.enqueueDetailSyncWithCompletion(
		key,
		[]any{"type", "pr-ci", "provider", string(change.Provider), "platform_host", change.PlatformHost, "repo_path", change.RepoPath, "number", change.Number},
		*repo, change.Number,
		func(ctx context.Context) error {
			currentRepo, currentMR := s.lookupPushedHeadMR(ctx, change)
			if currentRepo == nil || currentMR == nil {
				return nil
			}
			currentHeadSHA := currentMR.PlatformHeadSHA
			if currentHeadSHA == "" {
				currentHeadSHA = change.NewSHA
			}
			_, err := s.syncer.RefreshMRCIStatusForRepository(
				ctx,
				pushedHeadRepoRef(*currentRepo),
				currentRepo.ID,
				change.Number,
				currentHeadSHA,
			)
			return err
		},
		func(ctx context.Context) {
			currentRepo, currentMR := s.lookupPushedHeadMR(ctx, change)
			if currentRepo == nil || currentMR == nil {
				return
			}
			currentHeadSHA := currentMR.PlatformHeadSHA
			if currentHeadSHA == "" {
				currentHeadSHA = change.NewSHA
			}
			s.hub.Broadcast(Event{
				Type: "pr_ci_refreshed",
				Data: prCIRefreshedPayload{
					Provider:     string(repoProviderKind(*currentRepo)),
					PlatformHost: repoProviderHost(*currentRepo),
					RepoPath:     currentRepo.RepoPath,
					Owner:        currentRepo.Owner,
					Name:         currentRepo.Name,
					Number:       change.Number,
					HeadSHA:      currentHeadSHA,
					RefreshedAt:  formatUTCRFC3339(s.now().UTC()),
					Warnings:     []string{},
				},
			})
		},
	)
	if !started {
		return
	}
	s.hub.Broadcast(Event{
		Type: "pr_ci_refresh_queued",
		Data: prCIRefreshQueuedPayload{
			Provider:     string(repoProviderKind(*repo)),
			PlatformHost: repoProviderHost(*repo),
			RepoPath:     repo.RepoPath,
			Owner:        repo.Owner,
			Name:         repo.Name,
			Number:       change.Number,
			HeadSHA:      headSHA,
			Priority:     "low",
			QueuedAt:     formatUTCRFC3339(queuedAt),
		},
	})
}

func (s *Handler) lookupPushedHeadMR(ctx context.Context, change prmonitor.PushedHeadUpdate) (*db.Repo, *db.MergeRequest) {
	repo, err := s.db.GetActiveRepoByID(ctx, change.RepoID)
	if err != nil || repo == nil {
		return nil, nil
	}
	mr, err := s.db.GetVisibleMergeRequestByRepoIDAndNumber(ctx, repo.ID, change.Number)
	if err != nil {
		return repo.Row(), nil
	}
	return repo.Row(), mr
}

func pushedHeadMRNeedsCIRefresh(status string, hadPending, approvalRequired bool) bool {
	return status == "pending" || hadPending || approvalRequired
}

func pushedHeadMRNeedsMergeableRecheck(
	provider platform.Kind,
	mr *db.MergeRequest,
	pushedHeadSHA string,
) bool {
	if mr == nil || (provider != platform.KindGitea && provider != platform.KindForgejo) {
		return false
	}
	return mr.State == db.MergeRequestStateOpen &&
		!mr.IsDraft &&
		mr.MergeableState == "dirty" &&
		mr.PlatformHeadSHA == pushedHeadSHA
}

func pushedHeadRepoRef(repo db.Repo) ghclient.RepoRef {
	return ghclient.RepoRef{
		Platform:      repoProviderKind(repo),
		Owner:         repo.Owner,
		Name:          repo.Name,
		PlatformHost:  repoProviderHost(repo),
		RepoPath:      repo.RepoPath,
		Key:           repo.Key,
		WebURL:        repo.WebURL,
		CloneURL:      repo.CloneURL,
		DefaultBranch: repo.DefaultBranch,
	}
}

// maybeSchedulePushedHeadMergeableRecheck rechecks Gitea/Forgejo mergeability
// shortly after a pushed-head refresh reports dirty: those servers compute
// conflicts asynchronously after a push and return mergeable=false while still
// checking, without exposing a checking state or bumping updated_at when done.
func (s *Handler) maybeSchedulePushedHeadMergeableRecheck(
	change prmonitor.PushedHeadUpdate,
	mr *db.MergeRequest,
) {
	if s.syncer == nil || !pushedHeadMRNeedsMergeableRecheck(change.Provider, mr, change.NewSHA) {
		return
	}
	s.schedulePushedHeadMergeableRecheck(change, []time.Duration{2 * time.Second, 4 * time.Second})
}

func (s *Handler) schedulePushedHeadMergeableRecheck(
	change prmonitor.PushedHeadUpdate,
	delays []time.Duration,
) {
	if len(delays) == 0 {
		return
	}
	s.runBackground(func(bgCtx context.Context) {
		timer := time.NewTimer(delays[0])
		select {
		case <-bgCtx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		currentRepo, currentMR := s.lookupPushedHeadMR(bgCtx, change)
		if currentRepo == nil || !pushedHeadMRNeedsMergeableRecheck(change.Provider, currentMR, change.NewSHA) {
			return
		}
		attrs := []any{
			"type", "pr-mergeable",
			"provider", string(change.Provider),
			"platform_host", change.PlatformHost,
			"repo_path", change.RepoPath,
			"owner", change.Owner,
			"name", change.Name,
			"number", change.Number,
		}
		started := s.enqueueDetailSyncWithCompletion(
			pushedHeadPRKey(change),
			attrs,
			*currentRepo,
			change.Number,
			func(ctx context.Context) error {
				repo, mr := s.lookupPushedHeadMR(ctx, change)
				if repo == nil || !pushedHeadMRNeedsMergeableRecheck(change.Provider, mr, change.NewSHA) {
					return nil
				}
				return s.syncer.SyncMRForRepository(
					ctx,
					pushedHeadRepoRef(*repo),
					repo.ID,
					change.Number,
				)
			},
			func(ctx context.Context) {
				_, refreshedMR := s.lookupPushedHeadMR(ctx, change)
				if refreshedMR == nil {
					return
				}
				if refreshedMR.MergeableState != "dirty" {
					s.broadcastPRDetailRefreshed(ctx, change)
					return
				}
				if pushedHeadMRNeedsMergeableRecheck(change.Provider, refreshedMR, change.NewSHA) {
					s.schedulePushedHeadMergeableRecheck(change, delays[1:])
				}
			},
		)
		if !started && bgCtx.Err() == nil {
			s.schedulePushedHeadMergeableRecheck(change, delays[1:])
		}
	})
}

func pushedHeadPRKey(change prmonitor.PushedHeadUpdate) string {
	return "pr:" + strconv.FormatInt(change.RepoID, 10) + "#" + strconv.Itoa(change.Number)
}
