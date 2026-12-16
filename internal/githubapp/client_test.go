package githubapp

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.kenn.io/forge/internal/testutil/secrettest"

	"go.kenn.io/forge/githubapp"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/secretref"

	"go.kenn.io/forge/internal/githubapp/githubapptest"
)

// submitManifest plays the browser role: POST a manifest form to the
// fake's web surface and return the conversion code from the redirect.
func submitManifest(t *testing.T, fake *githubapptest.Fake, manifest githubapp.Manifest) string {
	t.Helper()
	manifestJSON, err := manifest.JSON()
	require.NoError(t, err)
	form := url.Values{"manifest": {manifestJSON}}
	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		fake.URL()+"/settings/apps/new?state=test-state",
		strings.NewReader(form.Encode()),
	)
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{
		Timeout: 5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusFound, resp.StatusCode)
	loc, err := url.Parse(resp.Header.Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "test-state", loc.Query().Get("state"))
	code := loc.Query().Get("code")
	require.NotEmpty(t, code)
	return code
}

func TestConvertManifest(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	fake := githubapptest.NewFake()
	t.Cleanup(fake.Close)
	manifest, err := NewManifest("kenn-forge-conv", "", "http://127.0.0.1:1/callback")
	require.NoError(err)
	code := submitManifest(t, fake, manifest)

	client := githubapp.NewClientWithBase(fake.APIBase())
	creds, err := client.ConvertManifest(t.Context(), code)
	require.NoError(err)

	assert := assert.New(t)
	assert.Equal("kenn-forge-conv", creds.Slug)
	assert.Positive(creds.ID)
	assert.Contains(creds.PEM, "RSA PRIVATE KEY")
	assert.NotEmpty(creds.ClientSecret)
	_, parseErr := githubapp.ParsePrivateKey([]byte(creds.PEM))
	require.NoError(parseErr)

	// Conversion codes are single use; replay must fail loudly so the
	// CLI reports a stale callback instead of silently re-creating.
	_, err = client.ConvertManifest(t.Context(), code)
	assert.True(githubapp.IsStatus(err, http.StatusNotFound), "got %v", err)
}

func TestMintInstallationToken(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	fake := githubapptest.NewFake()
	t.Cleanup(fake.Close)
	manifest, err := NewManifest("kenn-forge-mint", "", "http://127.0.0.1:1/callback")
	require.NoError(err)
	code := submitManifest(t, fake, manifest)
	client := githubapp.NewClientWithBase(fake.APIBase())
	creds, err := client.ConvertManifest(t.Context(), code)
	require.NoError(err)
	installID, err := fake.Install(creds.ID, "kenn-io")
	require.NoError(err)

	keyPath := filepath.Join(secrettest.Dir(t), "app.pem")
	require.NoError(os.WriteFile(keyPath, []byte(creds.PEM), 0o600))

	token, expires, err := mintInstallationToken(
		t.Context(), fake.APIBase(), creds.ID, secretref.Ref{File: keyPath}, installID,
	)
	require.NoError(err)
	assert := assert.New(t)
	assert.True(strings.HasPrefix(token, "ghs_"), "token %q", token)
	assert.Greater(time.Until(expires), 50*time.Minute)

	// The minted token must be usable as a plain bearer credential.
	rate, err := client.CoreRateLimit(t.Context(), token)
	require.NoError(err)
	assert.Equal(5000, rate.Limit)
}

// Only systemd can pass a credential, so this checks which source the mint
// tries to read.
func TestMintInstallationTokenReadsNamedCredential(t *testing.T) {
	t.Setenv("CREDENTIALS_DIRECTORY", "")
	_, _, err := mintInstallationToken(
		t.Context(), "http://127.0.0.1:1", 1, secretref.Ref{Credential: "app-key"}, 1,
	)
	var source *secretref.SourceError
	require.ErrorAs(t, err, &source)
	assert.Equal(t, "credential:app-key", source.Source)
}

func TestMintInstallationTokenRejectsWrongKey(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	fake := githubapptest.NewFake()
	t.Cleanup(fake.Close)
	manifest, err := NewManifest("kenn-forge-badkey", "", "http://127.0.0.1:1/callback")
	require.NoError(err)
	client := githubapp.NewClientWithBase(fake.APIBase())
	creds, err := client.ConvertManifest(
		t.Context(), submitManifest(t, fake, manifest),
	)
	require.NoError(err)
	installID, err := fake.Install(creds.ID, "kenn-io")
	require.NoError(err)

	// A key that does not match the app must be rejected by signature
	// verification, not just shape checks.
	otherKey := generateTestKey(t)
	wrongJWT, err := githubapp.SignAppJWT(creds.ID, otherKey, time.Now())
	require.NoError(err)
	_, err = client.CreateInstallationToken(t.Context(), wrongJWT, installID, nil)
	assert.True(t, githubapp.IsStatus(err, http.StatusUnauthorized), "got %v", err)
}

func TestAPIBaseForHost(t *testing.T) {
	t.Parallel()
	tests := []struct {
		host string
		want string
	}{
		{host: "", want: "https://api.github.com"},
		{host: "github.com", want: "https://api.github.com"},
		{host: "github.example.com", want: "https://github.example.com/api/v3"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, githubapp.APIBaseForHost(tt.host), "host %q", tt.host)
	}
}

func TestStatusErrorRetryDeadline(t *testing.T) {
	now := time.Date(2026, time.August, 19, 12, 0, 0, 0, time.UTC)
	rateResetHeader := make(http.Header)
	rateResetHeader.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10))
	rateResetHeader.Set("X-RateLimit-Remaining", "0")
	unrelatedResetHeader := make(http.Header)
	unrelatedResetHeader.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10))
	unrelatedResetHeader.Set("X-RateLimit-Remaining", "4999")
	for _, tt := range []struct {
		name   string
		header http.Header
		want   time.Time
	}{
		{
			name:   "retry after seconds",
			header: http.Header{"Retry-After": {"90"}},
			want:   now.Add(90 * time.Second),
		},
		{
			name:   "retry after date",
			header: http.Header{"Retry-After": {now.Add(time.Hour).Format(http.TimeFormat)}},
			want:   now.Add(time.Hour),
		},
		{
			name:   "rate limit reset",
			header: rateResetHeader,
			want:   now.Add(10 * time.Minute),
		},
		{
			name:   "unrelated forbidden response",
			header: unrelatedResetHeader,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := &githubapp.StatusError{StatusCode: http.StatusForbidden, Header: tt.header}
			assert.Equal(t, tt.want, err.RetryDeadline(now))
		})
	}
}
