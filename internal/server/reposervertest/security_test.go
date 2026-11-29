package reposervertest

import (
	"encoding/json/v2"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/testutil"
	"go.kenn.io/forge/internal/testutil/reposeed"
	"go.kenn.io/forge/internal/testutil/serverfake"
	"go.kenn.io/forge/internal/testutil/servertest"
	"go.kenn.io/forge/platform"
)

func TestAPIListRepoSecurityAlertsAndSummary(t *testing.T) {
	serverfake.RunParallelServerTest(t)
	require := require.New(t)
	assert := assert.New(t)

	srv, database, _, syncer := servertest.SetupTestServerWithConfigContent(t, `
[[repos]]
owner = "acme"
name = "widgets"

[[repos]]
provider = "gitlab"
platform_host = "gitlab.com"
owner = "group"
name = "service"
`, &serverfake.MockGH{})

	ghRepoID, err := reposeed.Seed(t.Context(), database, serverfake.VerifiedGitHubRepoIdentity("github.com", "acme", "widgets"))
	require.NoError(err)
	_, err = reposeed.Seed(t.Context(), database, db.RepoIdentity{
		Platform:     string(platform.KindGitLab),
		PlatformHost: "gitlab.com",
		Key:          platform.RepositoryIDKey(202),
		Owner:        "group",
		Name:         "service",
		RepoPath:     "group/service",
	})
	require.NoError(err)
	syncer.SetRepos([]ghclient.RepoRef{
		{Platform: platform.KindGitHub, PlatformHost: "github.com", Owner: "acme", Name: "widgets", RepoPath: "acme/widgets"},
		{Platform: platform.KindGitLab, PlatformHost: "gitlab.com", Owner: "group", Name: "service", RepoPath: "group/service"},
	})

	syncedAt := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	require.NoError(database.SaveRepoSecurityScan(t.Context(), ghRepoID, db.RepoSecurityScan{
		ScannerID:       "github_dependabot",
		ScannerName:     "GitHub Dependabot",
		ScannerKind:     string(platform.SecurityAlertKindDependency),
		ScannerSource:   "provider",
		Status:          "ok",
		LastAttemptedAt: syncedAt,
	}, []db.RepoSecurityAlert{
		{
			ExternalID:       "7",
			Kind:             string(platform.SecurityAlertKindDependency),
			Severity:         "critical",
			Title:            "Remote code execution in parser",
			CVEID:            "CVE-2026-9999",
			AdvisoryID:       "GHSA-9999-xxxx-yyyy",
			Identifiers:      []platform.SecurityAlertIdentifier{{Type: "CVE", Value: "CVE-2026-9999"}, {Type: "GHSA", Value: "GHSA-9999-xxxx-yyyy"}},
			PackageName:      "xml-parser",
			PackageEcosystem: "npm",
			ManifestPath:     "package-lock.json",
			PatchedVersion:   "2.4.1",
			FixAvailable:     true,
			WebURL:           "https://github.com/acme/widgets/security/dependabot/7",
			UpdatedAt:        &syncedAt,
		},
	}))

	rr := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/repos/summary", nil)
	require.Equal(http.StatusOK, rr.Code)

	var summaries []itemapi.RepoSummaryResponse
	require.NoError(json.Unmarshal(rr.Body.Bytes(), &summaries))

	var ghSummary, glSummary *itemapi.RepoSummaryResponse
	for i := range summaries {
		item := &summaries[i]
		if item.Name == "widgets" {
			ghSummary = item
		}
		if item.Name == "service" {
			glSummary = item
		}
	}
	require.NotNil(ghSummary)
	require.NotNil(ghSummary.Security)
	assert.Equal("available", ghSummary.Security.Status)
	assert.Equal(1, ghSummary.Security.OpenCount)
	assert.Equal(1, ghSummary.Security.CriticalCount)
	assert.Equal(1, ghSummary.Security.DistinctCVECount)
	assert.Equal(1, ghSummary.Security.FixAvailableCount)
	assert.Equal("critical", ghSummary.Security.HighestSeverity)

	require.NotNil(glSummary)
	require.NotNil(glSummary.Security)
	assert.Equal("unsupported", glSummary.Security.Status)

	alertsRR := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/repo/github/acme/widgets/security-alerts", nil)
	require.Equal(http.StatusOK, alertsRR.Code)

	var alertsResp itemapi.RepoSecurityAlertsResponse
	require.NoError(json.Unmarshal(alertsRR.Body.Bytes(), &alertsResp))
	assert.Equal("available", alertsResp.Summary.Status)
	require.Len(alertsResp.Alerts, 1)
	assert.Equal("Remote code execution in parser", alertsResp.Alerts[0].Title)
	assert.Equal("CVE-2026-9999", alertsResp.Alerts[0].CVEID)
	assert.Equal("2.4.1", alertsResp.Alerts[0].PatchedVersion)
	assert.True(alertsResp.Alerts[0].FixAvailable)

	hostAlertsRR := testutil.DoJSON(t, srv, http.MethodGet, "/api/v1/host/github.com/repo/github/acme/widgets/security-alerts", nil)
	require.Equal(http.StatusOK, hostAlertsRR.Code)
}
