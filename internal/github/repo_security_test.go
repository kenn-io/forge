package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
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
