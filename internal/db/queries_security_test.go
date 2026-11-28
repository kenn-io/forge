package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestSaveAndListRepoSecurityAlertsMultiScanner(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)

	d := openTestDB(t)
	ctx := t.Context()

	repoID := insertTestRepo(t, d, "acme", "widgets")

	t1 := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 5, 1, 11, 0, 0, 0, time.UTC)

	// Scanner 1: Dependabot with 2 alerts (1 critical CVE with fix, 1 medium GHSA-only without fix).
	require.NoError(d.SaveRepoSecurityScan(ctx, repoID, RepoSecurityScan{
		ScannerID:       "github_dependabot",
		ScannerName:     "GitHub Dependabot",
		ScannerKind:     string(platform.SecurityAlertKindDependency),
		ScannerSource:   "provider",
		Status:          "ok",
		LastAttemptedAt: t1,
	}, []RepoSecurityAlert{
		{
			ExternalID:       "1",
			Kind:             string(platform.SecurityAlertKindDependency),
			Severity:         "critical",
			Title:            "Critical HTTP/2 flaw",
			CVEID:            "CVE-2026-1001",
			AdvisoryID:       "GHSA-1111-2222-3333",
			Identifiers:      []platform.SecurityAlertIdentifier{{Type: "CVE", Value: "CVE-2026-1001"}, {Type: "GHSA", Value: "GHSA-1111-2222-3333"}},
			PackageName:      "golang.org/x/net",
			PackageEcosystem: "go",
			ManifestPath:     "go.mod",
			PatchedVersion:   "0.25.0",
			FixAvailable:     true,
			WebURL:           "https://github.com/acme/widgets/security/dependabot/1",
			UpdatedAt:        &t1,
		},
		{
			ExternalID:       "2",
			Kind:             string(platform.SecurityAlertKindDependency),
			Severity:         "medium",
			Title:            "Advisory without CVE",
			AdvisoryID:       "GHSA-4444-5555-6666",
			PackageName:      "lodash",
			PackageEcosystem: "npm",
			ManifestPath:     "package-lock.json",
			WebURL:           "https://github.com/acme/widgets/security/dependabot/2",
			UpdatedAt:        &t1,
		},
	}))

	// Scanner 2: Pluggable code scanner sharing the same CVE on one finding to test distinct CVE count.
	require.NoError(d.SaveRepoSecurityScan(ctx, repoID, RepoSecurityScan{
		ScannerID:       "local_code_scanner",
		ScannerName:     "Local Code Scanner",
		ScannerKind:     string(platform.SecurityAlertKindCodeScanning),
		ScannerSource:   "local",
		Status:          "ok",
		LastAttemptedAt: t2,
	}, []RepoSecurityAlert{
		{
			ExternalID: "RULE-99",
			Kind:       string(platform.SecurityAlertKindCodeScanning),
			Severity:   "high",
			Title:      "SQL injection risk",
			CVEID:      "CVE-2026-1001",
			UpdatedAt:  &t2,
		},
	}))

	scans, alerts, err := d.ListRepoSecurityAlerts(ctx, repoID)
	require.NoError(err)
	require.Len(scans, 2)
	require.Len(alerts, 3)

	// Ordered by severity: critical -> high -> medium.
	assert.Equal("critical", alerts[0].Severity)
	assert.Equal("high", alerts[1].Severity)
	assert.Equal(string(platform.SecurityAlertKindCodeScanning), alerts[1].Kind)
	assert.Equal("medium", alerts[2].Severity)

	summaries, err := d.ListRepoSummaries(ctx)
	require.NoError(err)
	require.Len(summaries, 1)
	sec := summaries[0].Security
	assert.Equal(SecuritySummaryStatusAvailable, sec.Status)
	assert.False(sec.Stale)
	assert.False(sec.Partial)
	assert.Equal(3, sec.OpenCount)
	assert.Equal(1, sec.CriticalCount)
	assert.Equal(1, sec.HighCount)
	assert.Equal(1, sec.MediumCount)
	assert.Equal("critical", sec.HighestSeverity)
	assert.Equal(1, sec.DistinctCVECount)
	assert.Equal(1, sec.FixAvailableCount)
	require.NotNil(sec.LastSyncedAt)
	assert.Equal(t2, *sec.LastSyncedAt)

	// Fixed/dismissed alerts disappear after resyncing the scanner.
	t3 := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	require.NoError(d.SaveRepoSecurityScan(ctx, repoID, RepoSecurityScan{
		ScannerID:       "github_dependabot",
		ScannerName:     "GitHub Dependabot",
		ScannerKind:     string(platform.SecurityAlertKindDependency),
		ScannerSource:   "provider",
		Status:          "ok",
		LastAttemptedAt: t3,
	}, nil))

	_, alerts, err = d.ListRepoSecurityAlerts(ctx, repoID)
	require.NoError(err)
	require.Len(alerts, 1)
	assert.Equal("local_code_scanner", alerts[0].ScannerID)

	// Transient error preserves cached alerts and marks scanner stale instead of confirmed zero.
	t4 := time.Date(2026, 5, 1, 13, 0, 0, 0, time.UTC)
	require.NoError(d.SaveRepoSecurityScan(ctx, repoID, RepoSecurityScan{
		ScannerID:       "local_code_scanner",
		ScannerName:     "Local Code Scanner",
		ScannerKind:     string(platform.SecurityAlertKindCodeScanning),
		ScannerSource:   "local",
		Status:          "error",
		StatusReason:    "upstream timeout",
		LastAttemptedAt: t4,
	}, nil))

	summaries, err = d.ListRepoSummaries(ctx)
	require.NoError(err)
	sec = summaries[0].Security
	assert.Equal(SecuritySummaryStatusPartial, sec.Status)
	assert.True(sec.Stale)
	assert.True(sec.Partial)
	assert.Equal(1, sec.OpenCount)
	assert.Equal("upstream timeout", sec.StatusReason)
}

func TestSummarizeRepoSecurityUnavailableStatesNeverLookLikeConfirmedZero(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)

	unsynced := SummarizeRepoSecurity(nil, nil, true)
	assert.Equal(SecuritySummaryStatusNotSynced, unsynced.Status)

	unsupported := SummarizeRepoSecurity(nil, nil, false)
	assert.Equal(SecuritySummaryStatusUnsupported, unsupported.Status)

	denied := SummarizeRepoSecurity([]RepoSecurityScan{{
		ScannerID:       "github_dependabot",
		Status:          "permission_denied",
		StatusReason:    "Dependabot alerts: read required",
		LastAttemptedAt: now,
	}}, nil, true)
	assert.Equal(SecuritySummaryStatusPermissionDenied, denied.Status)
	assert.Equal("Dependabot alerts: read required", denied.StatusReason)

	disabled := SummarizeRepoSecurity([]RepoSecurityScan{{
		ScannerID:       "github_dependabot",
		Status:          "disabled",
		StatusReason:    "Dependabot alerts are disabled",
		LastAttemptedAt: now,
	}}, nil, true)
	assert.Equal(SecuritySummaryStatusDisabled, disabled.Status)

	confirmedZero := SummarizeRepoSecurity([]RepoSecurityScan{{
		ScannerID:       "github_dependabot",
		Status:          "ok",
		LastSyncedAt:    &now,
		LastAttemptedAt: now,
	}}, nil, true)
	assert.Equal(SecuritySummaryStatusAvailable, confirmedZero.Status)
	assert.Equal(0, confirmedZero.OpenCount)
	assert.NotNil(confirmedZero.LastSyncedAt)
}
