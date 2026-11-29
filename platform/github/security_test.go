package github

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	gh "github.com/google/go-github/v93/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/platform"
)

func TestClientListOpenDependabotAlertsCursorPagination(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)

	var seenRequests []string
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRequests = append(seenRequests, r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("after") {
		case "":
			w.Header().Set("Link", `<`+server.URL+`/repos/acme/widgets/dependabot/alerts?state=open&per_page=100&after=cursor-2>; rel="next"`)
			_, _ = w.Write([]byte(`[
				{
					"number": 1,
					"state": "open",
					"html_url": "https://github.com/acme/widgets/security/dependabot/1",
					"dependency": {"package": {"ecosystem": "go", "name": "golang.org/x/net"}, "manifest_path": "go.mod"},
					"security_advisory": {
						"ghsa_id": "GHSA-aaaa-bbbb-cccc",
						"cve_id": "CVE-2026-1001",
						"summary": "HTTP/2 request smuggling",
						"severity": "critical"
					},
					"security_vulnerability": {
						"severity": "critical",
						"vulnerable_version_range": "< 0.25.0",
						"first_patched_version": {"identifier": "0.25.0"}
					}
				}
			]`))
		case "cursor-2":
			_, _ = w.Write([]byte(`[
				{
					"number": 2,
					"state": "open",
					"html_url": "https://github.com/acme/widgets/security/dependabot/2",
					"dependency": {"package": {"ecosystem": "npm", "name": "minimist"}, "manifest_path": "frontend/package-lock.json"},
					"security_advisory": {
						"ghsa_id": "GHSA-dddd-eeee-ffff",
						"summary": "Prototype pollution",
						"severity": "moderate"
					},
					"security_vulnerability": {
						"severity": "moderate",
						"vulnerable_version_range": "< 1.2.6"
					}
				}
			]`))
		default:
			assert.Failf("unexpected cursor", "cursor=%q", r.URL.Query().Get("after"))
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()

	httpClient := server.Client()
	client, err := NewClient(ClientConfig{
		Host:          "github.example.test",
		Read:          httpClient,
		Write:         httpClient,
		Notifications: httpClient,
		Clock:         time.Now,
		APIBase:       server.URL + "/",
	})
	require.NoError(err)

	provider, err := NewProvider(ProviderConfig{
		Host:   "github.example.test",
		Client: client,
		Clock:  time.Now,
	})
	require.NoError(err)

	assert.True(provider.Capabilities().ReadSecurityAlerts)
	scanners := provider.SecurityScanners()
	require.Len(scanners, 1)
	assert.Equal(ScannerIDDependabot, scanners[0].ID)
	assert.Equal(platform.SecurityAlertKindDependency, scanners[0].Kind)

	ref := platform.RepoRef{
		Platform: platform.KindGitHub,
		Host:     "github.example.test",
		Owner:    "acme",
		Name:     "widgets",
		RepoPath: "acme/widgets",
	}
	alerts, err := provider.ListOpenSecurityAlerts(t.Context(), ref, ScannerIDDependabot)
	require.NoError(err)
	require.Len(alerts, 2)
	assert.Len(seenRequests, 2)

	assert.Equal("1", alerts[0].ExternalID)
	assert.Equal(platform.SecurityAlertSeverityCritical, alerts[0].Severity)
	assert.Equal("CVE-2026-1001", alerts[0].CVEID)
	assert.Equal("GHSA-aaaa-bbbb-cccc", alerts[0].AdvisoryID)
	assert.Equal("golang.org/x/net", alerts[0].PackageName)
	assert.Equal("go", alerts[0].PackageEcosystem)
	assert.Equal("go.mod", alerts[0].ManifestPath)
	assert.Equal("0.25.0", alerts[0].PatchedVersion)
	assert.True(alerts[0].FixAvailable)

	assert.Equal("2", alerts[1].ExternalID)
	assert.Equal(platform.SecurityAlertSeverityMedium, alerts[1].Severity)
	assert.Empty(alerts[1].CVEID)
	assert.Equal("GHSA-dddd-eeee-ffff", alerts[1].AdvisoryID)
	assert.False(alerts[1].FixAvailable)
}

func TestClientListOpenDependabotAlertsErrorClassification(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		status   int
		headers  map[string]string
		body     string
		wantCode platform.PlatformErrorCode
	}{
		{
			name:     "dependabot disabled on repo",
			status:   http.StatusForbidden,
			body:     `{"message":"Dependabot alerts are disabled for this repository."}`,
			wantCode: platform.ErrCodeRepositoryFeatureDisabled,
		},
		{
			name:     "missing app or token permission",
			status:   http.StatusForbidden,
			body:     `{"message":"Resource not accessible by integration"}`,
			wantCode: platform.ErrCodePermissionDenied,
		},
		{
			name:   "rate limited",
			status: http.StatusForbidden,
			headers: map[string]string{
				"X-RateLimit-Remaining": "0",
				"X-RateLimit-Reset":     "2000000000",
			},
			body:     `{"message":"API rate limit exceeded"}`,
			wantCode: platform.ErrCodeRateLimited,
		},
		{
			name:     "not found",
			status:   http.StatusNotFound,
			body:     `{"message":"Not Found"}`,
			wantCode: platform.ErrCodeNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			httpClient := server.Client()
			client, err := NewClient(ClientConfig{
				Host:          "github.example.test",
				Read:          httpClient,
				Write:         httpClient,
				Notifications: httpClient,
				APIBase:       server.URL + "/",
				Clock:         func() time.Time { return time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC) },
			})
			require.NoError(t, err)

			_, err = client.ListOpenDependabotAlerts(t.Context(), "acme", "widgets")
			require.Error(t, err)
			var platformErr *platform.Error
			require.ErrorAs(t, err, &platformErr)
			assert.Equal(t, tc.wantCode, platformErr.Code)
		})
	}
}

func TestNormalizeDependabotAlertsExcludesNonOpen(t *testing.T) {
	t.Parallel()

	ref := platform.RepoRef{Platform: platform.KindGitHub, Host: "github.com", Owner: "acme", Name: "widgets"}
	raw := []*gh.DependabotAlert{
		{Number: new(1), State: new("open"), SecurityAdvisory: &gh.DependabotSecurityAdvisory{Summary: new("Open vuln"), Severity: new("high")}},
		{Number: new(2), State: new("fixed"), SecurityAdvisory: &gh.DependabotSecurityAdvisory{Summary: new("Fixed vuln"), Severity: new("critical")}},
		{Number: new(3), State: new("dismissed"), SecurityAdvisory: &gh.DependabotSecurityAdvisory{Summary: new("Dismissed vuln"), Severity: new("low")}},
		{Number: new(4), State: new("auto_dismissed"), SecurityAdvisory: &gh.DependabotSecurityAdvisory{Summary: new("Auto dismissed"), Severity: new("medium")}},
	}

	got := NormalizeDependabotAlerts(ref, raw)
	require.Len(t, got, 1)
	assert.Equal(t, "1", got[0].ExternalID)
	assert.Equal(t, platform.SecurityAlertSeverityHigh, got[0].Severity)
}

func TestClientListOpenDependabotAlertsBeyondFiftyPages(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)

	const totalPages = 52
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		page := 1
		if after := r.URL.Query().Get("after"); after != "" {
			parsed, err := strconv.Atoi(after)
			if !assert.NoError(err) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			page = parsed
		}
		if page < totalPages {
			w.Header().Set("Link", fmt.Sprintf(`<%s/repos/acme/widgets/dependabot/alerts?state=open&per_page=100&after=%d>; rel="next"`, server.URL, page+1))
		}
		_, _ = fmt.Fprintf(w, `[{"number":%d,"state":"open","security_advisory":{"summary":"Alert %d","severity":"low"}}]`, page, page)
	}))
	defer server.Close()

	httpClient := server.Client()
	client, err := NewClient(ClientConfig{
		Host:          "github.example.test",
		Read:          httpClient,
		Write:         httpClient,
		Notifications: httpClient,
		Clock:         time.Now,
		APIBase:       server.URL + "/",
	})
	require.NoError(err)

	alerts, err := client.ListOpenDependabotAlerts(t.Context(), "acme", "widgets")
	require.NoError(err)
	require.Len(alerts, totalPages)
	assert.Equal(1, alerts[0].GetNumber())
	assert.Equal(totalPages, alerts[totalPages-1].GetNumber())
}
