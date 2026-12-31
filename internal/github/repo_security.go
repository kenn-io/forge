package github

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/security"
)

// SecurityRegistry returns the Syncer's pluggable security scanner registry.
func (s *Syncer) SecurityRegistry() *security.Registry {
	if s == nil {
		return nil
	}
	return s.securityRegistry
}

// RegisterSecurityScanner registers an additional pluggable security scanner
// or detector that runs alongside provider-native scanners during repository
// sync.
func (s *Syncer) RegisterSecurityScanner(scanner security.Scanner) error {
	if s == nil || s.securityRegistry == nil {
		return errors.New("syncer security registry is unavailable")
	}
	return s.securityRegistry.Register(scanner)
}

func (s *Syncer) existingRepoClonePath(ctx context.Context, repo RepoRef) string {
	if s == nil || s.clones == nil {
		return ""
	}
	cloneCtx := withCloneRepositoryIdentity(ctx, repo)
	platformName := string(repoPlatform(repo))
	if clonePath, err := s.clones.ClonePathForContext(
		cloneCtx, platformName, repoHost(repo), repo.Owner, repo.Name,
	); err == nil {
		if info, statErr := os.Stat(clonePath); statErr == nil && info.IsDir() {
			return clonePath
		}
	}
	clones, err := s.clones.ClonesForContext(cloneCtx, platformName)
	if err != nil {
		return ""
	}
	for _, clone := range clones {
		if info, statErr := os.Stat(clone.Path); statErr == nil && info.IsDir() {
			return clone.Path
		}
	}
	return ""
}

func (s *Syncer) syncRepoSecurity(ctx context.Context, repo RepoRef, repoID int64) bool {
	if s == nil || s.securityRegistry == nil || s.db == nil {
		return true
	}
	target := security.Target{
		RepoID:    repoID,
		Repo:      platformRepoRef(repo),
		ClonePath: s.existingRepoClonePath(ctx, repo),
	}
	complete := true
	for _, run := range s.securityRegistry.ScanRepository(ctx, target) {
		if ctx.Err() != nil {
			return false
		}
		wait := syncBudgetWait(run.Result.Err)
		complete = complete && !wait && run.Result.Status != security.StatusError
		if wait {
			continue
		}
		scan := db.RepoSecurityScan{
			RepoID:          repoID,
			ScannerID:       run.Descriptor.ID,
			ScannerName:     run.Descriptor.Name,
			ScannerKind:     string(run.Descriptor.Kind),
			ScannerSource:   run.Descriptor.Source,
			Status:          string(run.Result.Status),
			StatusReason:    run.Result.StatusReason,
			LastAttemptedAt: run.Result.ScannedAt,
		}
		if run.Result.Status == security.StatusOK {
			scan.LastSyncedAt = &run.Result.ScannedAt
		}
		alerts := make([]db.RepoSecurityAlert, 0, len(run.Result.Alerts))
		for _, alert := range run.Result.Alerts {
			dbAlert := db.RepoSecurityAlert{
				RepoID:                 repoID,
				ScannerID:              run.Descriptor.ID,
				ScannerName:            run.Descriptor.Name,
				ExternalID:             alert.ExternalID,
				Kind:                   string(alert.Kind),
				State:                  alert.State,
				Severity:               string(alert.Severity),
				Title:                  alert.Title,
				CVEID:                  alert.CVEID,
				AdvisoryID:             alert.AdvisoryID,
				Identifiers:            alert.Identifiers,
				PackageName:            alert.PackageName,
				PackageEcosystem:       alert.PackageEcosystem,
				ManifestPath:           alert.ManifestPath,
				VulnerableVersionRange: alert.VulnerableVersionRange,
				PatchedVersion:         alert.PatchedVersion,
				FixAvailable:           alert.FixAvailable,
				WebURL:                 alert.WebURL,
			}
			if !alert.CreatedAt.IsZero() {
				t := alert.CreatedAt.UTC()
				dbAlert.CreatedAt = &t
			}
			if !alert.UpdatedAt.IsZero() {
				t := alert.UpdatedAt.UTC()
				dbAlert.UpdatedAt = &t
			}
			alerts = append(alerts, dbAlert)
		}
		if err := s.db.SaveRepoSecurityScan(ctx, repoID, scan, alerts); err != nil {
			slog.Warn("save repo security scan failed", "repo", repo.Owner+"/"+repo.Name, "scanner", scan.ScannerID, "err", err)
			complete = false
		}
	}
	return complete
}
