package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/security"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/platform"
	platformgithub "go.kenn.io/forge/platform/github"
)

func TestSyncerSyncsDependabotAndPluggableScanners(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)

	var phase atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/repos/acme/widgets/dependabot/alerts"):
			switch phase.Load() {
			case 0:
				_, _ = w.Write([]byte(`[
					{
						"number": 11,
						"state": "open",
						"html_url": "https://github.com/acme/widgets/security/dependabot/11",
						"dependency": {"package": {"ecosystem": "go", "name": "golang.org/x/crypto"}, "manifest_path": "go.mod"},
						"security_advisory": {"ghsa_id": "GHSA-1111-aaaa-bbbb", "cve_id": "CVE-2026-4001", "summary": "SSH auth bypass", "severity": "critical"},
						"security_vulnerability": {"severity": "critical", "first_patched_version": {"identifier": "0.31.0"}}
					}
				]`))
			case 1:
				// Alert fixed upstream; list is now empty.
				_, _ = w.Write([]byte(`[]`))
			default:
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"message":"upstream outage"}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		}
	}))
	defer server.Close()

	httpClient := server.Client()
	ghClient, err := platformgithub.NewClient(platformgithub.ClientConfig{
		Host:          "github.example.test",
		Read:          httpClient,
		Write:         httpClient,
		Notifications: httpClient,
		Clock:         time.Now,
		APIBase:       server.URL + "/",
	})
	require.NoError(err)

	provider, err := platformgithub.NewProvider(platformgithub.ProviderConfig{
		Host:   "github.example.test",
		Client: ghClient,
		Clock:  time.Now,
	})
	require.NoError(err)

	reg, err := platform.NewRegistry(provider)
	require.NoError(err)

	database := openTestDB(t)
	ctx := t.Context()
	repo := RepoRef{
		Platform:     platform.KindGitHub,
		PlatformHost: "github.example.test",
		Owner:        "acme",
		Name:         "widgets",
		RepoPath:     "acme/widgets",
		Key:          platform.RepositoryIDKey(101),
	}
	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform:     string(platform.KindGitHub),
		PlatformHost: "github.example.test",
		Key:          repo.Key,
		Owner:        repo.Owner,
		Name:         repo.Name,
		RepoPath:     repo.RepoPath,
	})
	require.NoError(err)

	syncer := NewSyncerWithRegistry(reg, database, nil, []RepoRef{repo}, time.Minute, nil, nil)
	require.NoError(syncer.RegisterSecurityScanner(security.FuncScanner{
		Desc: security.Descriptor{
			ID:     "custom_code_detector",
			Name:   "Custom Code Detector",
			Kind:   platform.SecurityAlertKindCodeScanning,
			Source: security.SourceLocal,
		},
		ScanFn: func(_ context.Context, _ security.Target) security.ScanResult {
			return security.ScanResult{
				Status: security.StatusOK,
				Alerts: []platform.SecurityAlert{{
					ExternalID: "CODE-7",
					Kind:       platform.SecurityAlertKindCodeScanning,
					Severity:   platform.SecurityAlertSeverityHigh,
					Title:      "Unchecked template input",
				}},
			}
		},
	}))

	// Phase 0: both Dependabot (1 critical CVE) and custom code scanner (1 high) succeed.
	syncer.syncRepoSecurity(ctx, repo, repoID)
	scans, alerts, err := database.ListRepoSecurityAlerts(ctx, repoID)
	require.NoError(err)
	require.Len(scans, 2)
	require.Len(alerts, 2)
	assert.Equal("critical", alerts[0].Severity)
	assert.Equal("CVE-2026-4001", alerts[0].CVEID)
	assert.Equal("high", alerts[1].Severity)
	assert.Equal(string(platform.SecurityAlertKindCodeScanning), alerts[1].Kind)

	// Phase 1: Dependabot alert fixed upstream -> disappears from open alerts.
	phase.Store(1)
	syncer.syncRepoSecurity(ctx, repo, repoID)
	_, alerts, err = database.ListRepoSecurityAlerts(ctx, repoID)
	require.NoError(err)
	require.Len(alerts, 1)
	assert.Equal("custom_code_detector", alerts[0].ScannerID)

	// Phase 2: Dependabot fails with 500 -> recorded as error while preserving previous last_synced_at.
	phase.Store(2)
	syncer.syncRepoSecurity(ctx, repo, repoID)
	scans, _, err = database.ListRepoSecurityAlerts(ctx, repoID)
	require.NoError(err)
	summary := db.SummarizeRepoSecurity(scans, alerts, true)
	assert.Equal(db.SecuritySummaryStatusPartial, summary.Status)
	assert.True(summary.Stale)
	assert.True(summary.Partial)
}

func TestSyncerPassesExistingClonePathAndPreservesLocalScansOnBudgetWait(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)

	remote := setupBareRemoteForSyncTest(t)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/repos/acme/widgets"),
			strings.HasSuffix(r.URL.Path, "/repositories/102"):
			assert.NoError(json.NewEncoder(w).Encode(&gh.Repository{
				ID:            new(int64(102)),
				Name:          new("widgets"),
				Owner:         &gh.User{Login: new("acme")},
				HasIssues:     new(true),
				DefaultBranch: new("main"),
				CloneURL:      new(remote),
			}))
		case strings.HasSuffix(r.URL.Path, "/repos/acme/widgets/dependabot/alerts"):
			_, _ = io.WriteString(w, `[]`)
		default:
			_, _ = io.WriteString(w, `[]`)
		}
	}))
	defer server.Close()

	httpClient := server.Client()
	ghClient, err := platformgithub.NewClient(platformgithub.ClientConfig{
		Host:          "github.example.test",
		Read:          httpClient,
		Write:         httpClient,
		Notifications: httpClient,
		Clock:         time.Now,
		APIBase:       server.URL + "/",
	})
	require.NoError(err)

	provider, err := platformgithub.NewProvider(platformgithub.ProviderConfig{
		Host:   "github.example.test",
		Client: ghClient,
		Clock:  time.Now,
	})
	require.NoError(err)

	reg, err := platform.NewRegistry(provider)
	require.NoError(err)

	database := openTestDB(t)
	ctx := t.Context()
	repo := RepoRef{
		Platform:     platform.KindGitHub,
		PlatformHost: "github.example.test",
		Owner:        "acme",
		Name:         "widgets",
		RepoPath:     "acme/widgets",
		Key:          platform.RepositoryIDKey(102),
		CloneURL:     remote,
	}
	repoID, err := reposeed.Seed(ctx, database, db.RepoIdentity{
		Platform:     string(platform.KindGitHub),
		PlatformHost: "github.example.test",
		Key:          repo.Key,
		Owner:        repo.Owner,
		Name:         repo.Name,
		RepoPath:     repo.RepoPath,
	})
	require.NoError(err)

	clones := gitclone.New(t.TempDir(), nil)
	expectedClonePath, err := clones.ClonePathForContext(
		withCloneRepositoryIdentity(ctx, repo),
		string(platform.KindGitHub),
		repo.PlatformHost,
		repo.Owner,
		repo.Name,
	)
	require.NoError(err)

	syncer := NewSyncerWithRegistry(reg, database, clones, []RepoRef{repo}, time.Minute, nil, nil)

	var seenClonePath string
	require.NoError(syncer.RegisterSecurityScanner(security.FuncScanner{
		Desc: security.Descriptor{
			ID:     "local_clone_detector",
			Name:   "Local Clone Detector",
			Kind:   platform.SecurityAlertKindSecretScanning,
			Source: security.SourceLocal,
		},
		AppliesFn: func(target security.Target) bool {
			return target.ClonePath != ""
		},
		ScanFn: func(_ context.Context, target security.Target) security.ScanResult {
			seenClonePath = target.ClonePath
			return security.ScanResult{
				Status: security.StatusOK,
				Alerts: []platform.SecurityAlert{{
					ExternalID: "LOCAL-1",
					Kind:       platform.SecurityAlertKindSecretScanning,
					Severity:   platform.SecurityAlertSeverityHigh,
					Title:      "Hardcoded token in config",
				}},
			}
		},
	}))

	// 1. Repository synchronization passes the existing local clone path to clone-based scanners.
	require.NoError(syncer.syncRepo(ctx, repo))
	assert.Equal(expectedClonePath, seenClonePath)
	_, alerts, err := database.ListRepoSecurityAlerts(ctx, repoID)
	require.NoError(err)
	require.Len(alerts, 1)
	assert.Equal("local_clone_detector", alerts[0].ScannerID)

	// 2. When a provider scanner is deferred by sync budget exhaustion, completed local scanners still persist.
	budgetSyncer := NewSyncerWithRegistry(reg, database, clones, []RepoRef{repo}, time.Minute, nil, nil)
	budgetReg, err := security.NewRegistry()
	require.NoError(err)
	budgetSyncer.securityRegistry = budgetReg
	require.NoError(budgetSyncer.RegisterSecurityScanner(security.FuncScanner{
		Desc: security.Descriptor{
			ID:     "provider_deferred",
			Name:   "Deferred Provider Scanner",
			Kind:   platform.SecurityAlertKindDependency,
			Source: security.SourceProvider,
		},
		ScanFn: func(_ context.Context, _ security.Target) security.ScanResult {
			return security.ScanResult{
				Status: security.StatusError,
				Err:    platform.ErrSyncBudgetExhausted,
			}
		},
	}))
	require.NoError(budgetSyncer.RegisterSecurityScanner(security.FuncScanner{
		Desc: security.Descriptor{
			ID:     "local_after_budget_wait",
			Name:   "Local After Budget Wait",
			Kind:   platform.SecurityAlertKindCodeScanning,
			Source: security.SourceLocal,
		},
		AppliesFn: func(target security.Target) bool {
			return target.ClonePath != ""
		},
		ScanFn: func(_ context.Context, target security.Target) security.ScanResult {
			assert.Equal(expectedClonePath, target.ClonePath)
			return security.ScanResult{
				Status: security.StatusOK,
				Alerts: []platform.SecurityAlert{{
					ExternalID: "CODE-99",
					Kind:       platform.SecurityAlertKindCodeScanning,
					Severity:   platform.SecurityAlertSeverityMedium,
					Title:      "Unsafe SQL interpolation",
				}},
			}
		},
	}))

	budgetSyncer.syncRepoSecurity(ctx, repo, repoID)
	scans, alerts, err := database.ListRepoSecurityAlerts(ctx, repoID)
	require.NoError(err)
	var scannerIDs []string
	for _, sc := range scans {
		scannerIDs = append(scannerIDs, sc.ScannerID)
	}
	assert.NotContains(scannerIDs, "provider_deferred", "budget-deferred scanner should be skipped")
	assert.Contains(scannerIDs, "local_after_budget_wait", "completed local scanner should still be saved")
	var alertIDs []string
	for _, a := range alerts {
		alertIDs = append(alertIDs, a.ExternalID)
	}
	assert.Contains(alertIDs, "CODE-99")
}
