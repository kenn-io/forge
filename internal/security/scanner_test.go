package security

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

var _ platform.SecurityScannerReader = (*fakeSecurityProvider)(nil)

type fakeSecurityProvider struct {
	kind     platform.Kind
	host     string
	scanners []platform.SecurityScannerDescriptor
	alerts   map[string][]platform.SecurityAlert
	errs     map[string]error
}

func (f *fakeSecurityProvider) Platform() platform.Kind { return f.kind }
func (f *fakeSecurityProvider) Host() string            { return f.host }
func (f *fakeSecurityProvider) Capabilities() platform.Capabilities {
	return platform.Capabilities{ReadSecurityAlerts: len(f.scanners) > 0}
}

func (f *fakeSecurityProvider) SecurityScanners() []platform.SecurityScannerDescriptor {
	return f.scanners
}

func (f *fakeSecurityProvider) ListOpenSecurityAlerts(
	_ context.Context, _ platform.RepoRef, scannerID string,
) ([]platform.SecurityAlert, error) {
	if err := f.errs[scannerID]; err != nil {
		return nil, err
	}
	return f.alerts[scannerID], nil
}

func TestRegistryRunsProviderAndCustomPluggableScannersIndependently(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)

	provider := &fakeSecurityProvider{
		kind: platform.KindGitHub,
		host: "github.com",
		scanners: []platform.SecurityScannerDescriptor{
			{ID: "github_dependabot", Name: "GitHub Dependabot", Kind: platform.SecurityAlertKindDependency},
			{ID: "github_code_scanning", Name: "GitHub Code Scanning", Kind: platform.SecurityAlertKindCodeScanning},
		},
		alerts: map[string][]platform.SecurityAlert{
			"github_dependabot": {
				{
					ExternalID:     "1",
					Severity:       "moderate",
					Title:          "Dependency vuln",
					CVEID:          "cve-2026-0001",
					PatchedVersion: "1.2.3",
				},
			},
		},
		errs: map[string]error{
			"github_code_scanning": platform.PermissionDenied(platform.KindGitHub, "github.com", errors.New("403")),
		},
	}
	providerReg, err := platform.NewRegistry(provider)
	require.NoError(err)

	reg, err := NewRegistry()
	require.NoError(err)
	fixedNow := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	reg.SetClock(func() time.Time { return fixedNow })
	reg.RegisterSource(NewProviderScannerSource(func() *platform.Registry { return providerReg }))

	require.NoError(reg.Register(FuncScanner{
		Desc: Descriptor{
			ID:     "local_osv",
			Name:   "Local OSV",
			Kind:   platform.SecurityAlertKindDependency,
			Source: SourceLocal,
		},
		AppliesFn: func(target Target) bool { return target.ClonePath != "" },
		ScanFn: func(_ context.Context, _ Target) ScanResult {
			return ScanResult{
				Status: StatusOK,
				Alerts: []platform.SecurityAlert{
					{ExternalID: "OSV-1", Severity: "critical", Title: "Local finding"},
				},
			}
		},
	}))

	target := Target{
		RepoID:    42,
		Repo:      platform.RepoRef{Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "widgets"},
		ClonePath: "/tmp/widgets.git",
	}
	runs := reg.ScanRepository(t.Context(), target)
	require.Len(runs, 3)

	assert.Equal("github_dependabot", runs[0].Descriptor.ID)
	assert.Equal(StatusOK, runs[0].Result.Status)
	require.Len(runs[0].Result.Alerts, 1)
	assert.Equal(platform.SecurityAlertSeverityMedium, runs[0].Result.Alerts[0].Severity)
	assert.Equal("CVE-2026-0001", runs[0].Result.Alerts[0].CVEID)
	assert.True(runs[0].Result.Alerts[0].FixAvailable)

	assert.Equal("github_code_scanning", runs[1].Descriptor.ID)
	assert.Equal(StatusPermissionDenied, runs[1].Result.Status)
	assert.Contains(runs[1].Result.StatusReason, "access denied")

	assert.Equal("local_osv", runs[2].Descriptor.ID)
	assert.Equal(SourceLocal, runs[2].Descriptor.Source)
	assert.Equal(StatusOK, runs[2].Result.Status)
	require.Len(runs[2].Result.Alerts, 1)
	assert.Equal(platform.SecurityAlertSeverityCritical, runs[2].Result.Alerts[0].Severity)
	assert.Equal(fixedNow, runs[2].Result.ScannedAt)
}

func TestRegistryRejectsDuplicateScannerID(t *testing.T) {
	t.Parallel()
	reg, err := NewRegistry(FuncScanner{Desc: Descriptor{ID: "dup"}})
	require.NoError(t, err)
	err = reg.Register(FuncScanner{Desc: Descriptor{ID: "dup"}})
	require.Error(t, err)
}

func TestRegistryReturnsEmptyForUnsupportedProvider(t *testing.T) {
	t.Parallel()
	providerReg, err := platform.NewRegistry(&fakeSecurityProvider{
		kind: platform.KindGitLab,
		host: "gitlab.com",
	})
	require.NoError(t, err)

	reg, err := NewRegistry()
	require.NoError(t, err)
	reg.RegisterSource(NewProviderScannerSource(func() *platform.Registry { return providerReg }))

	runs := reg.ScanRepository(t.Context(), Target{
		Repo: platform.RepoRef{Platform: platform.KindGitLab, Host: "gitlab.com", Owner: "group", Name: "project"},
	})
	assert.Empty(t, runs)
}
