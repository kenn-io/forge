package devbox

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json/v2"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/githubapp"
)

func TestBrokerAdmissionAndCredentialProtocol(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	var member atomic.Bool
	member.Store(true)
	var permission atomic.Value
	permission.Store("write")
	var excessiveScope atomic.Bool
	var repositoryScope atomic.Value
	repositoryScope.Store("")
	var repositoryID atomic.Int64
	repositoryID.Store(42)
	var projectBRepositoryID atomic.Int64
	projectBRepositoryID.Store(43)
	var tokenRepositoryID atomic.Int64
	tokenRepositoryID.Store(42)
	var staleLookupStatus atomic.Int64
	var rejectRefreshedLookup atomic.Bool
	var revokeRefreshedMembership atomic.Bool
	var minted atomic.Int32
	var lookupMinted atomic.Int32
	var installationLookups atomic.Int32
	var apiCalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/app/installations/23" {
			installationLookups.Add(1)
		}
		switch r.URL.Path {
		case "/repos/contributor-a/project-fork":
			assert.Equal("Bearer fixture-lookup-token", r.Header.Get("Authorization"))
			_, _ = fmt.Fprint(w, `{"id":143,"parent":{"name":"project-b","owner":{"id":99}}}`)
		case "/repos/contributor-a/project":
			assert.Equal("Bearer fixture-lookup-token", r.Header.Get("Authorization"))
			writeForkMetadataFixture(w, "project", "fork-main")
		case "/repos/contributor-a/non-fork":
			_, _ = fmt.Fprint(w, `{"id":146,"fork":false}`)
		case "/repos/contributor-a/foreign-parent":
			_, _ = fmt.Fprint(w, `{"id":144,"parent":{"name":"project","owner":{"id":100,"login":"example-org"}}}`)
		case "/repos/contributor-a/unavailable":
			w.WriteHeader(http.StatusInternalServerError)
		case "/app/installations/23":
			_, _ = fmt.Fprint(w, `{"id":23,"app_id":17,"app_slug":"example-app","target_type":"Organization","account":{"id":99,"login":"example-org","type":"Organization"},"repository_selection":"selected","permissions":{"workflows":"write"}}`)
		case "/app/installations/23/access_tokens":
			var request struct {
				Repositories  []string          `json:"repositories"`
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if !assert.NoError(json.UnmarshalRead(r.Body, &request)) {
				return
			}
			if len(request.Repositories) == 0 {
				assert.Empty(request.RepositoryIDs)
				assert.Equal(map[string]string{"metadata": "read"}, request.Permissions)
				assert.NotEmpty(r.Header.Get("Authorization"))
				lookupMinted.Add(1)
				writeLookupTokenFixture(t, w, request.Permissions)
				return
			}
			if !assert.Len(request.Repositories, 1) {
				return
			}
			assert.Empty(request.RepositoryIDs)
			if request.Permissions["contents"] == "write" {
				assert.Equal("write", request.Permissions["workflows"])
			} else {
				assert.NotContains(request.Permissions, "workflows")
			}
			var repo githubapp.Repository
			token := "fixture-installation-token"
			switch request.Repositories[0] {
			case "project":
				repo = githubapp.Repository{ID: tokenRepositoryID.Load(), Name: "project"}
				if repo.ID == 44 {
					token = "fixture-replacement-token"
				}
			case "project-b":
				repo = githubapp.Repository{ID: projectBRepositoryID.Load(), Name: "project-b"}
				token = "fixture-project-b-token"
				if repo.ID == 45 {
					token = "fixture-replacement-token"
				}
			default:
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = fmt.Fprint(w, `{"message":"Repository not accessible to installation"}`)
				return
			}
			minted.Add(1)
			permissions := request.Permissions
			if excessiveScope.Load() {
				permissions["administration"] = "write"
			}
			repositories := []githubapp.Repository{repo}
			switch repositoryScope.Load() {
			case "multiple":
				repositories = append(repositories, githubapp.Repository{ID: 44, Name: "another-project"})
			case "wrong name":
				repositories[0].Name = "another-project"
			case "missing ID":
				repositories[0].ID = 0
			case "changed ID":
				if request.Permissions["contents"] != "" {
					repositories[0].ID = 44
				}
			}
			data, err := json.Marshal(githubapp.InstallationToken{
				Token: token, ExpiresAt: time.Now().Add(time.Hour),
				Repositories: repositories, Permissions: permissions,
			})
			if assert.NoError(err) {
				_, _ = w.Write(data)
			}
		case "/user/1234":
			_, _ = fmt.Fprint(w, `{"id":1234,"login":"developer-a"}`)
		case "/orgs/example-org/members/developer-a":
			if member.Load() && (!revokeRefreshedMembership.Load() || r.Header.Get("Authorization") != "Bearer fixture-replacement-token") {
				w.WriteHeader(http.StatusNoContent)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case "/repos/example-org/project":
			if status := int(staleLookupStatus.Load()); status != 0 &&
				(r.Header.Get("Authorization") == "Bearer fixture-installation-token" || rejectRefreshedLookup.Load()) {
				w.WriteHeader(status)
				return
			}
			_, _ = fmt.Fprintf(w, `{"id":%d,"name":"project","owner":{"id":99},"default_branch":"main"}`, repositoryID.Load())
		case "/repos/example-org/project/collaborators/developer-a/permission":
			_, _ = fmt.Fprintf(w, `{"permission":%q,"user":{"id":1234}}`, permission.Load())
		case "/repos/example-org/project-b":
			_, _ = fmt.Fprintf(w, `{"id":%d,"name":"project-b","owner":{"id":99},"default_branch":"main"}`, projectBRepositoryID.Load())
		case "/repos/example-org/project-b/collaborators/developer-a/permission":
			_, _ = fmt.Fprint(w, `{"permission":"write","user":{"id":1234}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(err)
	keyPath := filepath.Join(secretDir(t), "app.pem")
	require.NoError(os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	}), 0o600))
	uid := uint32(os.Getuid())
	if uid == 0 {
		uid = 1000
	}
	broker, err := NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"),
		Installations: []Installation{{
			AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
			AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
		}},
		Accounts: []Account{{UID: uid, GitHubUserID: 1234}},
	})
	require.NoError(err)
	broker.base, err = url.Parse(api.URL + "/")
	require.NoError(err)
	broker.apps = githubapp.NewClientWithBase(api.URL)
	request := CredentialRequest{Repository: "example-org/project", Profile: "git"}
	credential, err := broker.Credential(t.Context(), uid, request)
	require.NoError(err)
	assert.True(credential.Writable)
	assert.Equal("example-app", credential.AppSlug)
	assert.Equal(int64(1234), credential.GitHubUserID)
	assert.Equal(int64(42), credential.RepositoryID)
	assert.Equal(int32(2), minted.Load())

	_, err = broker.Credential(t.Context(), uid, request)
	require.NoError(err)
	assert.Equal(int32(2), minted.Load(), "tokens are reused after fresh authorization")
	credential, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: "example-org/project-b", Profile: "git"})
	require.NoError(err)
	assert.Equal(int64(43), credential.RepositoryID)
	assert.Equal("fixture-project-b-token", credential.Token)
	assert.Equal(int32(4), minted.Load())
	credential, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: "contributor-a/project-fork", Profile: "git"})
	require.NoError(err)
	assert.Equal("fixture-project-b-token", credential.Token)
	assert.Equal(int64(143), credential.RepositoryID)
	credential, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: "contributor-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal("fixture-installation-token", credential.Token)
	assert.Equal(int64(142), credential.RepositoryID)
	assert.Equal("fork-main", credential.DefaultBranch)
	assert.Equal(int32(4), minted.Load(), "forks reuse the upstream tokens")
	for _, profile := range []string{"push", "pr"} {
		before := apiCalls.Load()
		credential, err := broker.Credential(t.Context(), uid, CredentialRequest{Repository: "contributor-a/project", Profile: profile})
		require.ErrorContains(err, "repository is not admitted for devbox GitHub access", profile)
		assert.Nil(credential, profile)
		assert.Equal(before, apiCalls.Load(), "refused profiles make no GitHub lookup")
	}
	for _, test := range []struct{ repository, message string }{
		{"contributor-a/non-fork", "not admitted"},
		{"contributor-a/foreign-parent", "not admitted"},
		{"contributor-a/unavailable", "GitHub fork unavailable"},
	} {
		before := installationLookups.Load()
		beforeMinted := minted.Load()
		_, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: test.repository, Profile: "git"})
		require.ErrorContains(err, test.message, test.repository)
		assert.Equal(before, installationLookups.Load(), "refused fork lookups make no installation lookup")
		assert.Equal(beforeMinted, minted.Load(), "refused fork lookups mint no repository token")
	}
	_, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: "example-org/not-installed", Profile: "git"})
	require.ErrorContains(err, "Repository not accessible to installation")
	assert.Equal(int32(4), minted.Load(), "an unavailable repository receives no token")
	credential, err = broker.Credential(t.Context(), uid, request)
	require.NoError(err)
	assert.Equal("fixture-installation-token", credential.Token)
	assert.Equal(int32(4), minted.Load(), "another repository must not replace the cached credential")
	repositoryID.Store(44)
	beforeMismatch := minted.Load()
	_, err = broker.Credential(t.Context(), uid, request)
	require.ErrorContains(err, "repository identity")
	assert.Equal(beforeMismatch+1, minted.Load(), "a fresh identity mismatch stops after one refresh")
	repositoryID.Store(42)
	member.Store(false)
	_, err = broker.Credential(t.Context(), uid, request)
	require.ErrorContains(err, "not a member")
	member.Store(true)
	permission.Store("read")
	credential, err = broker.Credential(t.Context(), uid, request)
	require.NoError(err)
	assert.False(credential.Writable)
	_, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: request.Repository, Profile: "push"})
	require.ErrorContains(err, "write permission")
	credential, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: "contributor-a/project", Profile: "git"})
	require.NoError(err)
	assert.False(credential.Writable)
	_, err = broker.Credential(t.Context(), uid+1, request)
	require.ErrorContains(err, "not enrolled")
	_, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: "personal/project", Profile: "git"})
	require.ErrorContains(err, "not admitted")

	require.NoError(broker.Erase(t.Context(), uid, request.Repository))
	excessiveScope.Store(true)
	_, err = broker.Credential(t.Context(), uid, request)
	require.ErrorContains(err, "unexpected repository scope")
	excessiveScope.Store(false)
	for _, test := range []struct{ scope, message string }{
		{"multiple", "unexpected repository scope"},
		{"wrong name", "unexpected repository scope"},
		{"missing ID", "unexpected repository scope"},
		{"changed ID", "credential repository differs"},
	} {
		require.NoError(broker.Erase(t.Context(), uid, request.Repository))
		repositoryScope.Store(test.scope)
		credential, err := broker.Credential(t.Context(), uid, request)
		require.ErrorContains(err, test.message, test.scope)
		assert.Nil(credential, "a credential for a different repository must not reach the caller")
	}
	repositoryScope.Store("")
	require.NoError(broker.Erase(t.Context(), uid, "EXAMPLE-ORG/PROJECT"))
	beforeUnrelated := minted.Load()
	credential, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: "example-org/project-b", Profile: "git"})
	require.NoError(err)
	assert.Equal("fixture-project-b-token", credential.Token)
	assert.Equal(beforeUnrelated, minted.Load(), "erasing one repository preserves unrelated cached credentials")
	{
		_, err := broker.Credential(t.Context(), uid, request)
		require.NoError(err)
		before := minted.Load()
		beforeLookup := lookupMinted.Load()
		require.NoError(broker.Erase(t.Context(), uid, "contributor-a/project-fork"))
		_, err = broker.Credential(t.Context(), uid, request)
		require.NoError(err)
		assert.Equal(before, minted.Load(), "erasing a renamed fork preserves other repositories")
		_, err = broker.Credential(t.Context(), uid, CredentialRequest{Repository: "example-org/project-b", Profile: "git"})
		require.NoError(err)
		assert.Equal(before+2, minted.Load(), "erasing a renamed fork evicts its parent's tokens")
		assert.Equal(beforeLookup, lookupMinted.Load(), "erasing a fork preserves the lookup token")
	}
	require.ErrorContains(broker.Erase(t.Context(), uid, "contributor-a/unavailable"), "GitHub fork unavailable")

	for _, test := range []struct {
		name             string
		status           int
		rejectRefreshed  bool
		revokeMembership bool
		wantError        string
		wantMints        int32
	}{
		{name: "reused private name", status: http.StatusNotFound, wantMints: 2},
		{name: "changed repository identity", wantMints: 2},
		{name: "still unavailable", status: http.StatusNotFound, rejectRefreshed: true, wantError: "repository unavailable", wantMints: 1},
		{name: "upstream failure", status: http.StatusServiceUnavailable, wantError: "repository unavailable"},
		{name: "membership revoked during refresh", status: http.StatusNotFound, revokeMembership: true, wantError: "not a member", wantMints: 1},
	} {
		require.NoError(broker.Erase(t.Context(), uid, request.Repository))
		repositoryID.Store(42)
		tokenRepositoryID.Store(42)
		staleLookupStatus.Store(0)
		rejectRefreshedLookup.Store(false)
		revokeRefreshedMembership.Store(false)
		credential, err := broker.Credential(t.Context(), uid, request)
		require.NoError(err)
		assert.Equal(int64(42), credential.RepositoryID)

		repositoryID.Store(44)
		tokenRepositoryID.Store(44)
		staleLookupStatus.Store(int64(test.status))
		rejectRefreshedLookup.Store(test.rejectRefreshed)
		revokeRefreshedMembership.Store(test.revokeMembership)
		before := minted.Load()
		credential, err = broker.Credential(t.Context(), uid, request)
		assert.Equal(before+test.wantMints, minted.Load(), test.name)
		if test.wantError != "" {
			require.ErrorContains(err, test.wantError, test.name)
			assert.Nil(credential)
			continue
		}
		require.NoError(err, test.name)
		assert.Equal(int64(44), credential.RepositoryID)
		assert.Equal("fixture-replacement-token", credential.Token)
		credential, err = broker.Credential(t.Context(), uid, request)
		require.NoError(err)
		assert.Equal(int64(44), credential.RepositoryID)
		assert.Equal(before+2, minted.Load(), "the refreshed credentials are cached")
	}
	require.NoError(broker.Erase(t.Context(), uid, request.Repository))
	repositoryID.Store(42)
	tokenRepositoryID.Store(42)
	staleLookupStatus.Store(0)
	revokeRefreshedMembership.Store(false)
	{
		forkRequest := CredentialRequest{Repository: "contributor-a/project-fork", Profile: "git"}
		_, err := broker.Credential(t.Context(), uid, forkRequest)
		require.NoError(err)
		projectBRepositoryID.Store(45)
		credential, err := broker.Credential(t.Context(), uid, forkRequest)
		require.NoError(err)
		assert.Equal("fixture-replacement-token", credential.Token)
		assert.Equal(int64(143), credential.RepositoryID)
		require.NoError(broker.Erase(t.Context(), uid, "example-org/project-b"))
		projectBRepositoryID.Store(43)
	}

	if runtime.GOOS != "linux" || os.Getuid() == 0 {
		return // The deployed socket admission uses Linux non-root peer credentials.
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", broker.config.Socket)
	require.NoError(err)
	t.Cleanup(func() { _ = listener.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- serveLocal(ctx, listener, &http.Server{Handler: brokerHandler(broker), ConnContext: unixPeerContext})
	}()
	t.Cleanup(func() { cancel(); assert.NoError(<-serverDone) })
	client := NewBrokerClient(broker.config.Socket)
	t.Cleanup(client.Close)
	var output, stderr strings.Builder
	err = RunCredential(t.Context(), client, "get", strings.NewReader("protocol=https\nhost=github.com\npath=example-org/project.git\n\n"), &output, &stderr)
	require.NoError(err)
	assert.Contains(output.String(), "password=fixture-installation-token")
	assert.Contains(stderr.String(), "read-only")
	output.Reset()
	err = RunCredential(t.Context(), client, "get", strings.NewReader("protocol=https\nhost=github.com\npath=contributor-a/project.git\n\n"), &output, &stderr)
	require.NoError(err)
	assert.Contains(output.String(), "password=fixture-installation-token")
	beforeErase := minted.Load()
	err = RunCredential(t.Context(), client, "erase", strings.NewReader("protocol=https\nhost=github.com\npath=contributor-a/project.git\n\n"), &output, &stderr)
	require.NoError(err)
	output.Reset()
	err = RunCredential(t.Context(), client, "get", strings.NewReader("protocol=https\nhost=github.com\npath=contributor-a/project.git\n\n"), &output, &stderr)
	require.NoError(err)
	assert.Contains(output.String(), "password=fixture-installation-token")
	assert.Equal(beforeErase+2, minted.Load(), "Git erase renews the fork's upstream credentials")
	err = RunCredential(t.Context(), client, "get", strings.NewReader("protocol=https\nhost=example.com\npath=example-org/project\n\n"), &output, &stderr)
	require.ErrorContains(err, "HTTPS github.com")

	// A TCP request cannot claim a UID through an HTTP header.
	remote := httptest.NewServer(brokerHandler(broker))
	t.Cleanup(remote.Close)
	resp, err := remote.Client().Post(remote.URL+"/v1/credentials", "application/json", strings.NewReader(`{"repository":"example-org/project","profile":"git"}`))
	require.NoError(err)
	defer resp.Body.Close()
	assert.Equal(http.StatusUnauthorized, resp.StatusCode)
	assert.Equal("application/problem+json", resp.Header.Get("Content-Type"))
	var problem struct {
		Code string `json:"code"`
	}
	require.NoError(json.UnmarshalRead(resp.Body, &problem))
	assert.Equal("unauthorized", problem.Code)
}

type serviceFixture struct {
	broker              *Broker
	uid                 uint32
	developerUID        uint32
	humanChecks         atomic.Int32
	forkLookups         atomic.Int32
	installationLookups atomic.Int32
	tokensMinted        atomic.Int32
	repositoryID        atomic.Int64
	tokenID             atomic.Int64
	mintedPerms         atomic.Value
	contentsMinted      atomic.Int32
	workflows           atomic.Value
}

func TestBrokerForkLookupRetainsTokenAfterBadGateway(t *testing.T) {
	assert := assert.New(t)
	fixture := newServiceAccountFixture(t)
	var minted, lookups atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/23/access_tokens":
			var request githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &request)) {
				return
			}
			assert.Empty(request.Repositories)
			assert.Equal(map[string]string{"metadata": "read"}, request.Permissions)
			minted.Add(1)
			writeLookupTokenFixture(t, w, request.Permissions)
		case "/repos/contributor-a/project-a":
			lookups.Add(1)
			assert.Equal("Bearer fixture-lookup-token", r.Header.Get("Authorization"))
			http.Error(w, `{"message":"Bad gateway"}`, http.StatusBadGateway)
		default:
			assert.Fail("unexpected lookup request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	fixture.broker.base, _ = url.Parse(api.URL + "/")
	fixture.broker.apps = githubapp.NewClientWithBase(api.URL)
	for range 2 {
		_, _, _, err := fixture.broker.forkUpstream(t.Context(), "contributor-a", "project-a")
		require.ErrorContains(t, err, "502")
	}
	assert.Equal(int32(1), minted.Load())
	assert.Equal(int32(2), lookups.Load())
}

func TestBrokerForkLookupRenewsRejectedToken(t *testing.T) {
	assert := assert.New(t)
	fixture := newServiceAccountFixture(t)
	var minted, lookups atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/23/access_tokens":
			var request githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &request)) {
				return
			}
			assert.Empty(request.Repositories)
			assert.Equal(map[string]string{"metadata": "read"}, request.Permissions)
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: fmt.Sprintf("lookup-%d", minted.Add(1)), ExpiresAt: time.Now().Add(time.Hour),
				Permissions: request.Permissions,
			}))
		case "/repos/contributor-a/project-a":
			lookups.Add(1)
			if r.Header.Get("Authorization") == "Bearer lookup-1" {
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
				return
			}
			assert.Equal("Bearer lookup-2", r.Header.Get("Authorization"))
			writeForkMetadataFixture(w, "project-a", "main")
		default:
			assert.Fail("unexpected lookup request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	fixture.broker.base, _ = url.Parse(api.URL + "/")
	fixture.broker.apps = githubapp.NewClientWithBase(api.URL)
	_, _, _, err := fixture.broker.forkUpstream(t.Context(), "contributor-a", "project-a")
	require.ErrorContains(t, err, "GitHub fork unavailable")
	_, _, _, err = fixture.broker.forkUpstream(t.Context(), "contributor-a", "project-a")
	require.NoError(t, err)
	assert.Equal(int32(2), minted.Load())
	assert.Equal(int32(2), lookups.Load())
}

// serviceRepositoryIDs are the fixture installation's repositories: project-a is
// the service account's writable repository, project-b its read-only dependency,
// and project-c is installed but not listed for it.
var serviceRepositoryIDs = map[string]int64{"project-a": 42, "project-b": 43, "project-c": 44}

func newServiceAccountFixture(t *testing.T) *serviceFixture {
	t.Helper()
	fixture := &serviceFixture{uid: 2001, developerUID: 2002}
	fixture.repositoryID.Store(42)
	fixture.workflows.Store("")
	idOf := func(name string) int64 {
		if name == "project-a" {
			return fixture.repositoryID.Load()
		}
		return serviceRepositoryIDs[name]
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		name, isRepo := strings.CutPrefix(r.URL.Path, "/repos/example-org/")
		switch {
		case strings.HasPrefix(r.URL.Path, "/repos/contributor-a/"):
			fixture.forkLookups.Add(1)
			assert.Equal(t, "Bearer fixture-lookup-token", r.Header.Get("Authorization"))
			writeForkMetadataFixture(w, strings.TrimPrefix(r.URL.Path, "/repos/contributor-a/"), "")
		case r.URL.Path == "/user/1234":
			_, _ = fmt.Fprint(w, `{"id":1234,"login":"developer-a"}`)
		case r.URL.Path == "/orgs/example-org/members/developer-a":
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/collaborators/developer-a/permission"):
			_, _ = fmt.Fprint(w, `{"permission":"write"}`)
		case r.URL.Path == "/app/installations/23":
			fixture.installationLookups.Add(1)
			permissions := "{}"
			if grant := fixture.workflows.Load().(string); grant != "" {
				permissions = fmt.Sprintf(`{"workflows":%q}`, grant)
			}
			_, _ = fmt.Fprintf(w, `{"id":23,"app_id":17,"target_type":"Organization","account":{"id":99,"login":"example-org","type":"Organization"},"repository_selection":"selected","permissions":%s}`, permissions)
		case r.URL.Path == "/app/installations/23/access_tokens":
			fixture.tokensMinted.Add(1)
			var request githubapp.InstallationTokenRequest
			if !assert.NoError(t, json.UnmarshalRead(r.Body, &request)) {
				return
			}
			if len(request.Repositories) == 0 {
				assert.Empty(t, request.RepositoryIDs)
				assert.Equal(t, map[string]string{"metadata": "read"}, request.Permissions)
				writeLookupTokenFixture(t, w, request.Permissions)
				return
			}
			if !assert.Len(t, request.Repositories, 1) {
				return
			}
			repository := request.Repositories[0]
			id := serviceRepositoryIDs[repository]
			if repository == "project-a" && fixture.tokenID.Load() != 0 {
				id = fixture.tokenID.Load()
			}
			if request.Permissions["contents"] != "" {
				fixture.contentsMinted.Add(1)
				fixture.mintedPerms.Store(request.Permissions)
			}
			data, err := json.Marshal(githubapp.InstallationToken{
				Token: "fixture-installation-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: id, Name: repository}},
				Permissions:  request.Permissions,
			})
			if assert.NoError(t, err) {
				_, _ = w.Write(data)
			}
		case r.URL.Path == "/user/5555",
			strings.HasPrefix(r.URL.Path, "/orgs/example-org/members/"),
			strings.Contains(r.URL.Path, "/collaborators/"):
			fixture.humanChecks.Add(1)
			http.NotFound(w, r)
		case isRepo && serviceRepositoryIDs[name] != 0:
			_, _ = fmt.Fprintf(w, `{"id":%d,"name":%q,"owner":{"id":99},"default_branch":"main"}`, idOf(name), name)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	keyPath := writeAppKey(t)
	var err error
	fixture.broker, err = NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"),
		Installations: []Installation{{
			AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
			AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
		}},
		Accounts: []Account{{
			UID: fixture.uid, GitHubUserID: 5555, Login: "example-app[bot]", Service: true,
			WriteRepositoryIDs: []int64{42}, ReadRepositoryIDs: []int64{43},
		}, {UID: fixture.developerUID, GitHubUserID: 1234, Login: "developer-a"}},
	})
	require.NoError(t, err)
	fixture.broker.base, err = url.Parse(api.URL + "/")
	require.NoError(t, err)
	fixture.broker.apps = githubapp.NewClientWithBase(api.URL)
	return fixture
}

func writeForkMetadataFixture(w http.ResponseWriter, parent, defaultBranch string) {
	_, _ = fmt.Fprintf(w, `{"id":142,"parent":{"name":%q,"owner":{"id":99}}`, parent)
	if defaultBranch != "" {
		_, _ = fmt.Fprintf(w, `,"default_branch":%q`, defaultBranch)
	}
	_, _ = fmt.Fprint(w, `}`)
}

func writeLookupTokenFixture(t *testing.T, w http.ResponseWriter, permissions map[string]string) {
	t.Helper()
	data, err := json.Marshal(githubapp.InstallationToken{
		Token: "fixture-lookup-token", ExpiresAt: time.Now().Add(time.Hour),
		Permissions: permissions,
	})
	if assert.NoError(t, err) {
		_, _ = w.Write(data)
	}
}

func writeAppKey(t *testing.T) string {
	t.Helper()
	keyPath, _ := writeAppKeyWithPair(t)
	return keyPath
}

func TestBrokerServiceAccountMintsWritableTokenWithoutMembership(t *testing.T) {
	fixture := newServiceAccountFixture(t)
	for _, profile := range []string{"git", "push", "pr"} {
		credential, err := fixture.broker.Credential(t.Context(), fixture.uid,
			CredentialRequest{Repository: "example-org/project-a", Profile: profile})
		require.NoError(t, err, profile)
		assert.NotEmpty(t, credential.Token, profile)
		assert.True(t, credential.Writable, profile)
		assert.Equal(t, int64(5555), credential.GitHubUserID, profile)
		assert.Equal(t, int64(42), credential.RepositoryID, profile)
		assert.Equal(t, "main", credential.DefaultBranch, profile)
	}
	assert.Zero(t, fixture.humanChecks.Load(), "service accounts skip user, membership, and permission checks")
}

func TestBrokerWorkflowPermissions(t *testing.T) {
	for _, profile := range []string{"git", "pr"} {
		t.Run(profile, func(t *testing.T) {
			fixture := newServiceAccountFixture(t)
			request := CredentialRequest{Repository: "example-org/project-a", Profile: profile}
			for _, grant := range []string{"", "read", "write", ""} {
				fixture.workflows.Store(grant)
				_, err := fixture.broker.Credential(t.Context(), fixture.uid, request)
				require.NoError(t, err)
				want := map[string]string{"metadata": "read", "contents": "write"}
				if profile == "pr" {
					want["pull_requests"] = "write"
					want["checks"], want["statuses"] = "read", "read"
				}
				if grant == "write" {
					want["workflows"] = "write"
				}
				permissions, ok := fixture.mintedPerms.Load().(map[string]string)
				require.True(t, ok)
				assert.Equal(t, want, permissions, "installation workflows grant %q", grant)
			}
			assert.Equal(t, int32(3), fixture.contentsMinted.Load(), "permission changes replace cached tokens")
		})
	}
}

func TestBrokerServiceAccountStillChecksRepositoryIdentity(t *testing.T) {
	fixture := newServiceAccountFixture(t)
	fixture.repositoryID.Store(43)
	_, err := fixture.broker.Credential(t.Context(), fixture.uid,
		CredentialRequest{Repository: "example-org/project-a", Profile: "pr"})
	require.ErrorContains(t, err, "repository identity")
	assert.Zero(t, fixture.humanChecks.Load())
}

func TestBrokerServiceAccountRejectsAnotherOrganizationsRepository(t *testing.T) {
	fixture := newServiceAccountFixture(t)
	_, err := fixture.broker.Credential(t.Context(), fixture.uid,
		CredentialRequest{Repository: "personal/project-a", Profile: "pr"})
	require.ErrorContains(t, err, "not admitted")
}

func TestBrokerServiceAccountRefusesContributorForks(t *testing.T) {
	fixture := newServiceAccountFixture(t)
	// project-a is the service account's writable upstream, so only the fork
	// owner keeps the upstream grant from reaching the fork.
	for _, profile := range []string{"git", "push", "pr"} {
		credential, err := fixture.broker.Credential(t.Context(), fixture.uid,
			CredentialRequest{Repository: "contributor-a/project-a", Profile: profile})
		require.ErrorContains(t, err, "repository is not admitted for this service account", profile)
		assert.Nil(t, credential, profile)
	}
	require.ErrorContains(t, fixture.broker.Erase(t.Context(), fixture.uid, "contributor-a/project-a"),
		"repository is not admitted for this service account")
	assert.Zero(t, fixture.forkLookups.Load(), "service accounts make no fork lookup")
	assert.Zero(t, fixture.installationLookups.Load(), "service accounts make no installation lookup")
	assert.Zero(t, fixture.tokensMinted.Load(), "service accounts mint no token for a fork")
}

func TestBrokerServiceAccountForkEraseKeepsUpstreamCredentials(t *testing.T) {
	fixture := newServiceAccountFixture(t)
	request := CredentialRequest{Repository: "example-org/project-a", Profile: "git"}
	_, err := fixture.broker.Credential(t.Context(), fixture.uid, request)
	require.NoError(t, err)
	before := fixture.tokensMinted.Load()
	require.ErrorContains(t, fixture.broker.Erase(t.Context(), fixture.uid, "contributor-a/project-a"),
		"repository is not admitted for this service account")
	_, err = fixture.broker.Credential(t.Context(), fixture.uid, request)
	require.NoError(t, err)
	assert.Equal(t, before, fixture.tokensMinted.Load(), "a refused fork erase keeps the upstream tokens cached")
}

func TestBrokerDeveloperForkUsesUpstreamGrant(t *testing.T) {
	fixture := newServiceAccountFixture(t)
	credential, err := fixture.broker.Credential(t.Context(), fixture.developerUID,
		CredentialRequest{Repository: "contributor-a/project-a", Profile: "git"})
	require.NoError(t, err)
	assert.Equal(t, int64(142), credential.RepositoryID)
	assert.True(t, credential.Writable)
	assert.Equal(t, int32(1), fixture.forkLookups.Load())
	before := fixture.tokensMinted.Load()
	require.NoError(t, fixture.broker.Erase(t.Context(), fixture.developerUID, "contributor-a/project-a"))
	assert.Equal(t, int32(2), fixture.forkLookups.Load(), "developer fork erase resolves the upstream")
	_, err = fixture.broker.Credential(t.Context(), fixture.developerUID,
		CredentialRequest{Repository: "contributor-a/project-a", Profile: "git"})
	require.NoError(t, err)
	assert.Equal(t, before+2, fixture.tokensMinted.Load(), "developer fork erase evicts the upstream tokens")
}

func TestBrokerServiceAccountReadsOnlyItsReadRepositories(t *testing.T) {
	for _, test := range []struct {
		name     string
		writeIDs []int64
	}{
		{"mixed grants", []int64{42}},
		{"read-only grants", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert := assert.New(t)
			fixture := newServiceAccountFixture(t)
			config := fixture.broker.config
			config.Accounts[0].WriteRepositoryIDs = test.writeIDs
			broker, err := NewBroker(config)
			require.NoError(t, err)
			broker.base, broker.apps = fixture.broker.base, fixture.broker.apps
			fixture.workflows.Store("write")
			credential, err := broker.Credential(t.Context(), fixture.uid,
				CredentialRequest{Repository: "example-org/project-b", Profile: "git"})
			require.NoError(t, err)
			assert.False(credential.Writable)
			assert.Equal(int64(43), credential.RepositoryID)
			permissions, ok := fixture.mintedPerms.Load().(map[string]string)
			require.True(t, ok)
			assert.Equal(map[string]string{"metadata": "read", "contents": "read"}, permissions)
			for _, profile := range []string{"push", "pr"} {
				before := fixture.contentsMinted.Load()
				credential, err := broker.Credential(t.Context(), fixture.uid,
					CredentialRequest{Repository: "example-org/project-b", Profile: profile})
				require.ErrorContains(t, err, "read-only access", profile)
				assert.Nil(credential, profile)
				assert.Equal(before, fixture.contentsMinted.Load(), "a refused %s request mints no repository token", profile)
			}
			before := fixture.contentsMinted.Load()
			credential, err = broker.Credential(t.Context(), fixture.uid,
				CredentialRequest{Repository: "example-org/project-c", Profile: "git"})
			require.ErrorContains(t, err, "not admitted for this service account")
			assert.Nil(credential)
			assert.Equal(before, fixture.contentsMinted.Load(), "an unlisted repository receives no token")
		})
	}
}

func TestBrokerServiceAccountRejectsUnlistedRepository(t *testing.T) {
	fixture := newServiceAccountFixture(t)
	for _, profile := range []string{"git", "push", "pr"} {
		credential, err := fixture.broker.Credential(t.Context(), fixture.uid,
			CredentialRequest{Repository: "example-org/project-c", Profile: profile})
		require.ErrorContains(t, err, "not admitted for this service account", profile)
		assert.Nil(t, credential, profile)
	}
	assert.Zero(t, fixture.contentsMinted.Load(), "an installed but unlisted repository receives no token")
}

func TestBrokerServiceAccountFollowsRepositoryIDNotName(t *testing.T) {
	fixture := newServiceAccountFixture(t)
	// The name project-a now belongs to a repository the account may not use.
	fixture.repositoryID.Store(44)
	fixture.tokenID.Store(44)
	_, err := fixture.broker.Credential(t.Context(), fixture.uid,
		CredentialRequest{Repository: "example-org/project-a", Profile: "push"})
	require.ErrorContains(t, err, "not admitted for this service account")
	assert.Zero(t, fixture.contentsMinted.Load())
}

func TestNewBrokerValidatesServiceRepositoryLists(t *testing.T) {
	keyPath := writeAppKey(t)
	for _, test := range []struct {
		name    string
		account Account
		want    string
	}{
		{"service without repositories", Account{UID: 2001, GitHubUserID: 5555, Service: true}, "require write_repository_ids or read_repository_ids"},
		{"repeated repository", Account{UID: 2001, GitHubUserID: 5555, Service: true, WriteRepositoryIDs: []int64{42}, ReadRepositoryIDs: []int64{42}}, "listed once"},
		{"repeated read repository", Account{UID: 2001, GitHubUserID: 5555, Service: true, ReadRepositoryIDs: []int64{43, 43}}, "listed once"},
		{"non-positive read repository", Account{UID: 2001, GitHubUserID: 5555, Service: true, ReadRepositoryIDs: []int64{0}}, "positive"},
		{"non-positive repository", Account{UID: 2001, GitHubUserID: 5555, Service: true, WriteRepositoryIDs: []int64{0}}, "positive"},
		{"developer with a repository list", Account{UID: 1001, GitHubUserID: 1234, WriteRepositoryIDs: []int64{42}}, "only to service accounts"},
	} {
		_, err := NewBroker(BrokerConfig{
			Socket: filepath.Join(t.TempDir(), "broker.sock"),
			Installations: []Installation{{
				AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
				AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
			}},
			Accounts: []Account{test.account},
		})
		require.ErrorContains(t, err, test.want, test.name)
	}
}

func writeAppKeyWithPair(t *testing.T) (string, *rsa.PrivateKey) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	keyPath := filepath.Join(secretDir(t), "app.pem")
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	}), 0o600))
	return keyPath, key
}

func verifyAppJWT(authHeader string, wantAppID int64, pub *rsa.PublicKey) error {
	token, ok := strings.CutPrefix(authHeader, "Bearer ")
	if !ok {
		return fmt.Errorf("expected Bearer JWT header, got %q", authHeader)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return fmt.Errorf("expected 3 JWT segments, got %d", len(parts))
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return fmt.Errorf("decode JWT payload: %w", err)
	}
	var claims struct {
		Iss string `json:"iss"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return fmt.Errorf("unmarshal JWT claims: %w", err)
	}
	if claims.Iss != strconv.FormatInt(wantAppID, 10) {
		return fmt.Errorf("JWT iss = %q, want %d", claims.Iss, wantAppID)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return fmt.Errorf("decode JWT signature: %w", err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return fmt.Errorf("verify JWT signature: %w", err)
	}
	return nil
}

func TestNewBrokerValidatesInstallations(t *testing.T) {
	keyPath := writeAppKey(t)
	badKeyPath := filepath.Join(secretDir(t), "bad.pem")
	require.NoError(t, os.WriteFile(badKeyPath, []byte("not a pem"), 0o600))
	validOrg := Installation{
		AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
		AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
	}
	for _, test := range []struct {
		name   string
		config BrokerConfig
		want   string
	}{
		{
			name:   "missing socket",
			config: BrokerConfig{Installations: []Installation{validOrg}},
			want:   "at least one GitHub App installation",
		},
		{
			name:   "no installations",
			config: BrokerConfig{Socket: filepath.Join(t.TempDir(), "broker.sock")},
			want:   "at least one GitHub App installation",
		},
		{
			name: "missing app_id",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{{
					InstallationID: 23, Account: "example-org", AccountID: 99,
					AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
				}},
			},
			want: "positive App, installation, and account IDs",
		},
		{
			name: "invalid account segment",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{{
					AppID: 17, InstallationID: 23, Account: "example/org", AccountID: 99,
					AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
				}},
			},
			want: "positive App, installation, and account IDs",
		},
		{
			name: "missing account_type",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{{
					AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
					PrivateKeyFile: keyPath,
				}},
			},
			want: "account_type must be Organization or User",
		},
		{
			name: "invalid account_type",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{{
					AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
					AccountType: "Bot", PrivateKeyFile: keyPath,
				}},
			},
			want: "account_type must be Organization or User",
		},
		{
			name: "duplicate account login case-insensitive",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{
					validOrg,
					{
						AppID: 18, InstallationID: 24, Account: "Example-Org", AccountID: 100,
						AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
					},
				},
			},
			want: "unique accounts, account IDs, and installation IDs",
		},
		{
			name: "duplicate account_id",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{
					validOrg,
					{
						AppID: 18, InstallationID: 24, Account: "other-org", AccountID: 99,
						AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
					},
				},
			},
			want: "unique accounts, account IDs, and installation IDs",
		},
		{
			name: "duplicate installation_id",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{
					validOrg,
					{
						AppID: 18, InstallationID: 23, Account: "other-org", AccountID: 100,
						AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
					},
				},
			},
			want: "unique accounts, account IDs, and installation IDs",
		},
		{
			name: "unreadable private key",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{{
					AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
					AccountType: AccountTypeOrganization, PrivateKeyFile: filepath.Join(secretDir(t), "missing.pem"),
				}},
			},
			want: "read App private key",
		},
		{
			name: "invalid private key",
			config: BrokerConfig{
				Socket: filepath.Join(t.TempDir(), "broker.sock"),
				Installations: []Installation{{
					AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
					AccountType: AccountTypeOrganization, PrivateKeyFile: badKeyPath,
				}},
			},
			want: "PEM",
		},
	} {
		_, err := NewBroker(test.config)
		require.ErrorContains(t, err, test.want, test.name)
	}

	// Lowercase account_type values canonicalize and installations may share one PEM.
	broker, err := NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"),
		Installations: []Installation{
			{
				AppID: 17, InstallationID: 23, Account: "org-a", AccountID: 99,
				AccountType: "organization", PrivateKeyFile: keyPath,
			},
			{
				AppID: 17, InstallationID: 24, Account: "user-a", AccountID: 1234,
				AccountType: "user", PrivateKeyFile: keyPath,
			},
		},
		Accounts: []Account{{UID: 1001, GitHubUserID: 1234}},
	})
	require.NoError(t, err)
	assert.Equal(t, AccountTypeOrganization, broker.installations[0].AccountType)
	assert.Equal(t, AccountTypeUser, broker.installations[1].AccountType)

	// Verify [[installations]] TOML struct tags decode cleanly into BrokerConfig.
	var multi BrokerConfig
	meta, err := toml.Decode(fmt.Sprintf(`
socket = %q

[[installations]]
app_id = 17
installation_id = 23
account = "org-a"
account_id = 99
account_type = "Organization"
private_key_file = %q

[[installations]]
app_id = 18
installation_id = 24
account = "user-a"
account_id = 1234
account_type = "User"
private_key_file = %q

[[accounts]]
uid = 1001
github_user_id = 1234
login = "user-a"
`, filepath.Join(t.TempDir(), "broker.sock"), keyPath, keyPath), &multi)
	require.NoError(t, err)
	assert.Empty(t, meta.Undecoded())
	_, err = NewBroker(multi)
	require.NoError(t, err)
}

func TestBrokerMultiInstallationRoutingAndCacheIsolation(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	keyOrgAPath, keyOrgA := writeAppKeyWithPair(t)
	keyOrgBPath, keyOrgB := writeAppKeyWithPair(t)
	keyUserPath, keyUser := writeAppKeyWithPair(t)

	var orgAMinted, orgBMinted, userMinted atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch strings.ToLower(r.URL.Path) {
		case "/app/installations/23":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 17, &keyOrgA.PublicKey))
			_, _ = fmt.Fprint(w, `{"id":23,"app_id":17,"app_slug":"org-a-app","target_type":"Organization","account":{"id":99,"login":"org-a","type":"Organization"},"permissions":{"workflows":"write"}}`)
		case "/app/installations/24":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 18, &keyOrgB.PublicKey))
			_, _ = fmt.Fprint(w, `{"id":24,"app_id":18,"app_slug":"org-b-app","target_type":"Organization","account":{"id":199,"login":"org-b","type":"Organization"},"permissions":{}}`)
		case "/app/installations/25":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 19, &keyUser.PublicKey))
			_, _ = fmt.Fprint(w, `{"id":25,"app_id":19,"app_slug":"user-a-app","target_type":"User","account":{"id":1234,"login":"developer-a","type":"User"},"permissions":{"workflows":"write"}}`)
		case "/app/installations/23/access_tokens":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 17, &keyOrgA.PublicKey))
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			assert.Equal([]string{"project"}, req.Repositories)
			if req.Permissions["contents"] == "" {
				assert.Equal(map[string]string{"metadata": "read", "members": "read"}, req.Permissions)
			}
			orgAMinted.Add(1)
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: "org-a-project-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: 42, Name: "project"}},
				Permissions:  req.Permissions,
			}))
		case "/app/installations/24/access_tokens":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 18, &keyOrgB.PublicKey))
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			assert.Equal([]string{"project"}, req.Repositories)
			if req.Permissions["contents"] == "" {
				assert.Equal(map[string]string{"metadata": "read", "members": "read"}, req.Permissions)
			}
			orgBMinted.Add(1)
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: "org-b-project-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: 142, Name: "project"}},
				Permissions:  req.Permissions,
			}))
		case "/app/installations/25/access_tokens":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 19, &keyUser.PublicKey))
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			assert.Equal([]string{"project"}, req.Repositories)
			assert.NotContains(req.Permissions, "members", "personal user installations must never request members:read")
			if req.Permissions["contents"] == "" {
				assert.Equal(map[string]string{"metadata": "read"}, req.Permissions)
			}
			userMinted.Add(1)
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: "user-a-project-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: 242, Name: "project"}},
				Permissions:  req.Permissions,
			}))
		case "/user/1234":
			_, _ = fmt.Fprint(w, `{"id":1234,"login":"developer-a"}`)
		case "/orgs/org-a/members/developer-a":
			assert.Equal("Bearer org-a-project-token", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNoContent)
		case "/orgs/org-b/members/developer-a":
			assert.Equal("Bearer org-b-project-token", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusNoContent)
		case "/repos/org-a/project":
			assert.Equal("Bearer org-a-project-token", r.Header.Get("Authorization"))
			_, _ = fmt.Fprint(w, `{"id":42,"name":"project","owner":{"id":99},"default_branch":"main-a"}`)
		case "/repos/org-a/project/collaborators/developer-a/permission":
			_, _ = fmt.Fprint(w, `{"permission":"write","user":{"id":1234}}`)
		case "/repos/org-b/project":
			assert.Equal("Bearer org-b-project-token", r.Header.Get("Authorization"))
			_, _ = fmt.Fprint(w, `{"id":142,"name":"project","owner":{"id":199},"default_branch":"main-b"}`)
		case "/repos/org-b/project/collaborators/developer-a/permission":
			_, _ = fmt.Fprint(w, `{"permission":"read","user":{"id":1234}}`)
		case "/repos/developer-a/project":
			assert.Equal("Bearer user-a-project-token", r.Header.Get("Authorization"))
			_, _ = fmt.Fprint(w, `{"id":242,"name":"project","owner":{"id":1234},"default_branch":"main-personal"}`)
		default:
			assert.Fail("unexpected API request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)

	broker, err := NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"),
		Installations: []Installation{
			{
				AppID: 17, InstallationID: 23, Account: "org-a", AccountID: 99,
				AccountType: AccountTypeOrganization, PrivateKeyFile: keyOrgAPath,
			},
			{
				AppID: 18, InstallationID: 24, Account: "org-b", AccountID: 199,
				AccountType: AccountTypeOrganization, PrivateKeyFile: keyOrgBPath,
			},
			{
				AppID: 19, InstallationID: 25, Account: "developer-a", AccountID: 1234,
				AccountType: AccountTypeUser, PrivateKeyFile: keyUserPath,
			},
		},
		Accounts: []Account{{UID: 1001, GitHubUserID: 1234, Login: "developer-a"}},
	})
	require.NoError(err)
	broker.base, err = url.Parse(api.URL + "/")
	require.NoError(err)
	broker.apps = githubapp.NewClientWithBase(api.URL)

	credA, err := broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal("org-a-project-token", credA.Token)
	assert.Equal("org-a-app", credA.AppSlug)
	assert.True(credA.Writable)
	assert.Equal(int64(42), credA.RepositoryID)
	assert.Equal("main-a", credA.DefaultBranch)

	credB, err := broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-b/project", Profile: "git"})
	require.NoError(err)
	assert.Equal("org-b-project-token", credB.Token)
	assert.Equal("org-b-app", credB.AppSlug)
	assert.False(credB.Writable)
	assert.Equal(int64(142), credB.RepositoryID)
	assert.Equal("main-b", credB.DefaultBranch)

	// Read-only permission in org-b blocks push even though developer-a can write org-a/project.
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-b/project", Profile: "push"})
	require.ErrorContains(err, "write permission")

	credPersonal, err := broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal("user-a-project-token", credPersonal.Token)
	assert.Equal("user-a-app", credPersonal.AppSlug)
	assert.True(credPersonal.Writable)
	assert.Equal(int64(242), credPersonal.RepositoryID)
	assert.Equal("main-personal", credPersonal.DefaultBranch)

	assert.Equal(int32(2), orgAMinted.Load())
	assert.Equal(int32(2), orgBMinted.Load())
	assert.Equal(int32(2), userMinted.Load())

	// Repeated requests hit each installation's own cache without cross-contaminating same-named repos.
	for _, check := range []struct {
		repo, wantToken string
		wantRepoID      int64
	}{
		{"ORG-A/PROJECT", "org-a-project-token", 42},
		{"org-b/project", "org-b-project-token", 142},
		{"DEVELOPER-A/project", "user-a-project-token", 242},
	} {
		cred, err := broker.Credential(t.Context(), 1001, CredentialRequest{Repository: check.repo, Profile: "git"})
		require.NoError(err, check.repo)
		assert.Equal(check.wantToken, cred.Token, check.repo)
		assert.Equal(check.wantRepoID, cred.RepositoryID, check.repo)
	}
	assert.Equal(int32(2), orgAMinted.Load())
	assert.Equal(int32(2), orgBMinted.Load())
	assert.Equal(int32(2), userMinted.Load())

	// Erasing org-a/project evicts only org-a's cached tokens; org-b/project and developer-a/project stay cached.
	require.NoError(broker.Erase(t.Context(), 1001, "org-a/project"))
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-b/project", Profile: "git"})
	require.NoError(err)
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal(int32(2), orgBMinted.Load(), "erasing org-a/project must keep org-b/project cached")
	assert.Equal(int32(2), userMinted.Load(), "erasing org-a/project must keep developer-a/project cached")
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal(int32(4), orgAMinted.Load(), "org-a/project re-mints after erase")

	// Erasing developer-a/project evicts only developer-a's cached tokens.
	require.NoError(broker.Erase(t.Context(), 1001, "developer-a/project"))
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-a/project", Profile: "git"})
	require.NoError(err)
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-b/project", Profile: "git"})
	require.NoError(err)
	assert.Equal(int32(4), orgAMinted.Load())
	assert.Equal(int32(2), orgBMinted.Load())
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal(int32(4), userMinted.Load())
}

func TestBrokerPersonalUserInstallation(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	keyPath := writeAppKey(t)

	var apiCalls atomic.Int32
	var userMinted atomic.Int32
	var installationJSON atomic.Value
	var repoOwnerID atomic.Int64
	var repoID atomic.Int64
	var tokenRepoID atomic.Int64
	var lastPerms atomic.Value
	repoOwnerID.Store(1234)
	repoID.Store(242)
	tokenRepoID.Store(242)
	installationJSON.Store(`{"id":25,"app_id":19,"app_slug":"user-a-app","target_type":"User","account":{"id":1234,"login":"developer-a","type":"User"},"permissions":{"workflows":"write"}}`)

	var orgInstallationJSON atomic.Value
	orgInstallationJSON.Store(`{"id":23,"app_id":17,"app_slug":"org-a-app","target_type":"Organization","account":{"id":99,"login":"org-a","type":"Organization"},"permissions":{}}`)

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/installations/25":
			_, _ = fmt.Fprint(w, installationJSON.Load().(string))
		case "/app/installations/23":
			_, _ = fmt.Fprint(w, orgInstallationJSON.Load().(string))
		case "/app/installations/25/access_tokens":
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			assert.NotContains(req.Permissions, "members")
			userMinted.Add(1)
			lastPerms.Store(req.Permissions)
			var token string
			switch {
			case req.Permissions["pull_requests"] == "write":
				token = "personal-pr-token"
			case req.Permissions["contents"] == "write":
				token = "personal-write-token"
				if tokenRepoID.Load() == 243 {
					token = "personal-replacement-write-token"
				}
			default:
				token = "personal-admission-token"
				if tokenRepoID.Load() == 243 {
					token = "personal-replacement-admission-token"
				}
			}
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: token, ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: tokenRepoID.Load(), Name: "project"}},
				Permissions:  req.Permissions,
			}))
		case "/repos/developer-a/project":
			assert.Contains([]string{"Bearer personal-admission-token", "Bearer personal-replacement-admission-token"}, r.Header.Get("Authorization"))
			_, _ = fmt.Fprintf(w, `{"id":%d,"name":"project","owner":{"id":%d},"default_branch":"main"}`, repoID.Load(), repoOwnerID.Load())
		default:
			assert.Fail("unexpected API request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)

	broker, err := NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"),
		Installations: []Installation{
			{
				AppID: 19, InstallationID: 25, Account: "developer-a", AccountID: 1234,
				AccountType: AccountTypeUser, PrivateKeyFile: keyPath,
			},
			{
				AppID: 17, InstallationID: 23, Account: "org-a", AccountID: 99,
				AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
			},
		},
		Accounts: []Account{
			{UID: 1001, GitHubUserID: 1234, Login: "developer-a"},
			{UID: 1002, GitHubUserID: 5678, Login: "developer-b"},
			{UID: 2001, GitHubUserID: 5555, Login: "example-app[bot]", Service: true, WriteRepositoryIDs: []int64{242}},
		},
	})
	require.NoError(err)
	broker.base, err = url.Parse(api.URL + "/")
	require.NoError(err)
	broker.apps = githubapp.NewClientWithBase(api.URL)

	// Owner gets git, push, and pr credentials on personal repositories, each with its profile token (never the internal admission token).
	for _, tc := range []struct{ profile, wantToken string }{
		{"git", "personal-write-token"},
		{"push", "personal-write-token"},
		{"pr", "personal-pr-token"},
	} {
		cred, err := broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: tc.profile})
		require.NoError(err, tc.profile)
		assert.Equal(tc.wantToken, cred.Token, tc.profile)
		assert.True(cred.Writable, tc.profile)
		assert.Equal("user-a-app", cred.AppSlug, tc.profile)
		assert.Equal(int64(1234), cred.GitHubUserID, tc.profile)
		assert.Equal(int64(242), cred.RepositoryID, tc.profile)
	}
	perms, ok := lastPerms.Load().(map[string]string)
	require.True(ok)
	assert.Equal(map[string]string{
		"metadata": "read", "contents": "write", "workflows": "write",
		"pull_requests": "write", "checks": "read", "statuses": "read",
	}, perms)

	// Another enrolled developer is denied on credential and erase with zero API calls and without evicting owner cache.
	beforeCalls := apiCalls.Load()
	beforeMints := userMinted.Load()
	for _, profile := range []string{"git", "push", "pr"} {
		cred, err := broker.Credential(t.Context(), 1002, CredentialRequest{Repository: "developer-a/project", Profile: profile})
		require.ErrorContains(err, "does not own this personal GitHub account", profile)
		assert.Nil(cred, profile)
	}
	require.ErrorContains(broker.Erase(t.Context(), 1002, "developer-a/project"), "does not own this personal GitHub account")
	assert.Equal(beforeCalls, apiCalls.Load(), "other developer makes no GitHub API calls against personal installation")

	// Service account is denied even when the personal repository ID appears in write_repository_ids.
	for _, profile := range []string{"git", "push", "pr"} {
		cred, err := broker.Credential(t.Context(), 2001, CredentialRequest{Repository: "developer-a/project", Profile: profile})
		require.ErrorContains(err, "not admitted for this service account", profile)
		assert.Nil(cred, profile)
	}
	require.ErrorContains(broker.Erase(t.Context(), 2001, "developer-a/project"), "not admitted for this service account")
	assert.Equal(beforeCalls, apiCalls.Load(), "service account makes no GitHub API calls against personal installation")

	// Owner's cached token survived the refused erase attempts.
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal(beforeMints, userMinted.Load())

	// Repository ID change refreshes the personal repository cache once.
	repoID.Store(243)
	tokenRepoID.Store(243)
	cred, err := broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal(int64(243), cred.RepositoryID)
	assert.Equal("personal-replacement-write-token", cred.Token)
	repoID.Store(242)
	tokenRepoID.Store(242)
	require.NoError(broker.Erase(t.Context(), 1001, "developer-a/project"))

	// Installation identity and repository owner mismatches fail closed.
	for _, tc := range []struct {
		name      string
		instJSON  string
		ownerID   int64
		wantError string
	}{
		{
			name:      "account type Organization on User installation",
			instJSON:  `{"id":25,"app_id":19,"app_slug":"user-a-app","target_type":"User","account":{"id":1234,"login":"developer-a","type":"Organization"}}`,
			ownerID:   1234,
			wantError: "does not match the admitted account and App",
		},
		{
			name:      "target_type mismatch",
			instJSON:  `{"id":25,"app_id":19,"app_slug":"user-a-app","target_type":"Organization","account":{"id":1234,"login":"developer-a","type":"User"}}`,
			ownerID:   1234,
			wantError: "does not match the admitted account and App",
		},
		{
			name:      "installation ID mismatch",
			instJSON:  `{"id":999,"app_id":19,"app_slug":"user-a-app","target_type":"User","account":{"id":1234,"login":"developer-a","type":"User"}}`,
			ownerID:   1234,
			wantError: "does not match the admitted account and App",
		},
		{
			name:      "suspended personal installation",
			instJSON:  `{"id":25,"app_id":19,"app_slug":"user-a-app","target_type":"User","account":{"id":1234,"login":"developer-a","type":"User"},"suspended_at":"2026-01-02T03:04:05Z"}`,
			ownerID:   1234,
			wantError: "does not match the admitted account and App",
		},
		{
			name:      "repository owner ID differs",
			instJSON:  `{"id":25,"app_id":19,"app_slug":"user-a-app","target_type":"User","account":{"id":1234,"login":"developer-a","type":"User"}}`,
			ownerID:   5678,
			wantError: "repository identity differs",
		},
	} {
		installationJSON.Store(tc.instJSON)
		repoOwnerID.Store(tc.ownerID)
		cred, err := broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
		require.ErrorContains(err, tc.wantError, tc.name)
		assert.Nil(cred, tc.name)
	}

	// Organization installation also rejects an installation whose GitHub account type is User.
	orgInstallationJSON.Store(`{"id":23,"app_id":17,"app_slug":"org-a-app","target_type":"User","account":{"id":99,"login":"org-a","type":"User"}}`)
	cred, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-a/project", Profile: "git"})
	require.ErrorContains(err, "does not match the admitted account and App")
	assert.Nil(cred)
}

func TestBrokerMultiInstallationForks(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	keyOrgAPath, keyOrgA := writeAppKeyWithPair(t)
	keyOrgBPath, keyOrgB := writeAppKeyWithPair(t)
	keyUserPath, keyUser := writeAppKeyWithPair(t)

	var orgALookupMints, orgBLookupMints atomic.Int32
	var orgAMints, orgBMints, userMints atomic.Int32
	var userInstallLookups atomic.Int32
	var rejectOrgALookupOnce atomic.Bool

	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch strings.ToLower(r.URL.Path) {
		case "/app/installations/23":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 17, &keyOrgA.PublicKey))
			_, _ = fmt.Fprint(w, `{"id":23,"app_id":17,"app_slug":"org-a-app","target_type":"Organization","account":{"id":99,"login":"org-a","type":"Organization"},"permissions":{}}`)
		case "/app/installations/24":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 18, &keyOrgB.PublicKey))
			_, _ = fmt.Fprint(w, `{"id":24,"app_id":18,"app_slug":"org-b-app","target_type":"Organization","account":{"id":199,"login":"org-b","type":"Organization"},"permissions":{}}`)
		case "/app/installations/25":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 19, &keyUser.PublicKey))
			userInstallLookups.Add(1)
			_, _ = fmt.Fprint(w, `{"id":25,"app_id":19,"app_slug":"user-a-app","target_type":"User","account":{"id":1234,"login":"developer-a","type":"User"},"permissions":{}}`)
		case "/app/installations/23/access_tokens":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 17, &keyOrgA.PublicKey))
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			if len(req.Repositories) == 0 {
				n := orgALookupMints.Add(1)
				assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
					Token: fmt.Sprintf("org-a-lookup-%d", n), ExpiresAt: time.Now().Add(time.Hour),
					Permissions: req.Permissions,
				}))
				return
			}
			orgAMints.Add(1)
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: "org-a-repo-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: 42, Name: req.Repositories[0]}},
				Permissions:  req.Permissions,
			}))
		case "/app/installations/24/access_tokens":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 18, &keyOrgB.PublicKey))
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			if len(req.Repositories) == 0 {
				n := orgBLookupMints.Add(1)
				assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
					Token: fmt.Sprintf("org-b-lookup-%d", n), ExpiresAt: time.Now().Add(time.Hour),
					Permissions: req.Permissions,
				}))
				return
			}
			orgBMints.Add(1)
			repoID := int64(142)
			if req.Repositories[0] == "secret" {
				repoID = 143
			}
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: "org-b-" + req.Repositories[0] + "-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: repoID, Name: req.Repositories[0]}},
				Permissions:  req.Permissions,
			}))
		case "/app/installations/25/access_tokens":
			assert.NoError(verifyAppJWT(r.Header.Get("Authorization"), 19, &keyUser.PublicKey))
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			assert.NotEmpty(req.Repositories, "personal user installations must never mint fork lookup tokens")
			userMints.Add(1)
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: "user-a-repo-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: 242, Name: req.Repositories[0]}},
				Permissions:  req.Permissions,
			}))
		case "/repos/contributor-a/public-fork":
			if rejectOrgALookupOnce.Swap(false) && r.Header.Get("Authorization") == "Bearer org-a-lookup-1" {
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
				return
			}
			_, _ = fmt.Fprint(w, `{"id":501,"default_branch":"fork-main","parent":{"name":"project","owner":{"id":199}}}`)
		case "/repos/contributor-a/private-fork":
			// Only org-b's lookup token can see this private fork of org-b/secret.
			if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer org-a-lookup-") {
				http.NotFound(w, r)
				return
			}
			assert.True(strings.HasPrefix(r.Header.Get("Authorization"), "Bearer org-b-lookup-"))
			_, _ = fmt.Fprint(w, `{"id":502,"default_branch":"private-branch","parent":{"name":"secret","owner":{"id":199}}}`)
		case "/repos/contributor-a/personal-fork":
			_, _ = fmt.Fprint(w, `{"id":503,"default_branch":"main","parent":{"name":"project","owner":{"id":1234}}}`)
		case "/user/1234":
			_, _ = fmt.Fprint(w, `{"id":1234,"login":"developer-a"}`)
		case "/orgs/org-a/members/developer-a", "/orgs/org-b/members/developer-a":
			w.WriteHeader(http.StatusNoContent)
		case "/repos/org-a/project":
			_, _ = fmt.Fprint(w, `{"id":42,"name":"project","owner":{"id":99},"default_branch":"main"}`)
		case "/repos/org-b/project":
			_, _ = fmt.Fprint(w, `{"id":142,"name":"project","owner":{"id":199},"default_branch":"main"}`)
		case "/repos/org-b/secret":
			_, _ = fmt.Fprint(w, `{"id":143,"name":"secret","owner":{"id":199},"default_branch":"main"}`)
		case "/repos/developer-a/project":
			_, _ = fmt.Fprint(w, `{"id":242,"name":"project","owner":{"id":1234},"default_branch":"main"}`)
		case "/repos/org-a/project/collaborators/developer-a/permission",
			"/repos/org-b/project/collaborators/developer-a/permission",
			"/repos/org-b/secret/collaborators/developer-a/permission":
			_, _ = fmt.Fprint(w, `{"permission":"write","user":{"id":1234}}`)
		default:
			assert.Fail("unexpected API request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)

	broker, err := NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"),
		Installations: []Installation{
			{
				AppID: 17, InstallationID: 23, Account: "org-a", AccountID: 99,
				AccountType: AccountTypeOrganization, PrivateKeyFile: keyOrgAPath,
			},
			{
				AppID: 18, InstallationID: 24, Account: "org-b", AccountID: 199,
				AccountType: AccountTypeOrganization, PrivateKeyFile: keyOrgBPath,
			},
			{
				AppID: 19, InstallationID: 25, Account: "developer-a", AccountID: 1234,
				AccountType: AccountTypeUser, PrivateKeyFile: keyUserPath,
			},
		},
		Accounts: []Account{{UID: 1001, GitHubUserID: 1234, Login: "developer-a"}},
	})
	require.NoError(err)
	broker.base, err = url.Parse(api.URL + "/")
	require.NoError(err)
	broker.apps = githubapp.NewClientWithBase(api.URL)

	// Warm caches for org-a/project and developer-a/project first.
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-a/project", Profile: "git"})
	require.NoError(err)
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
	require.NoError(err)
	beforeUserLookups := userInstallLookups.Load()

	// Public fork of org-b/project resolves through org-a's lookup token and routes to org-b.
	cred, err := broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "contributor-a/public-fork", Profile: "git"})
	require.NoError(err)
	assert.Equal("org-b-project-token", cred.Token)
	assert.Equal("org-b-app", cred.AppSlug)
	assert.Equal(int64(501), cred.RepositoryID)
	assert.Equal("fork-main", cred.DefaultBranch)
	assert.Equal(int32(1), orgALookupMints.Load())
	assert.Equal(int32(0), orgBLookupMints.Load())

	// Private fork of org-b/secret gets 404 from org-a's lookup token and falls through to org-b's lookup token.
	cred, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "contributor-a/private-fork", Profile: "git"})
	require.NoError(err)
	assert.Equal("org-b-secret-token", cred.Token)
	assert.Equal("org-b-app", cred.AppSlug)
	assert.Equal(int64(502), cred.RepositoryID)
	assert.Equal(int32(1), orgBLookupMints.Load())

	// Fork whose immediate parent is a configured personal User installation is refused.
	cred, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "contributor-a/personal-fork", Profile: "git"})
	require.ErrorContains(err, "not admitted")
	assert.Nil(cred)
	assert.Equal(beforeUserLookups, userInstallLookups.Load(), "personal user installation is never used for forks")

	// Erasing contributor-a/public-fork evicts only org-b/project (not org-a/project, developer-a/project, or lookup tokens).
	beforeOrgAMints := orgAMints.Load()
	beforeOrgBMints := orgBMints.Load()
	beforeUserMints := userMints.Load()
	require.NoError(broker.Erase(t.Context(), 1001, "contributor-a/public-fork"))
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-a/project", Profile: "git"})
	require.NoError(err)
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
	require.NoError(err)
	assert.Equal(beforeOrgAMints, orgAMints.Load(), "fork erase keeps same-named org-a/project cached")
	assert.Equal(beforeUserMints, userMints.Load(), "fork erase keeps same-named developer-a/project cached")
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "org-b/project", Profile: "git"})
	require.NoError(err)
	assert.Equal(beforeOrgBMints+2, orgBMints.Load(), "fork erase evicts parent org-b/project tokens")

	// A 401 on org-a's lookup token evicts only org-a's lookup token; org-b's lookup token stays cached.
	rejectOrgALookupOnce.Store(true)
	cred, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "contributor-a/public-fork", Profile: "git"})
	require.NoError(err, "falls through to org-b lookup when org-a lookup returns 401")
	assert.Equal("org-b-project-token", cred.Token)
	assert.Equal(int32(1), orgBLookupMints.Load(), "org-b lookup token stays cached")
	_, err = broker.Credential(t.Context(), 1001, CredentialRequest{Repository: "contributor-a/public-fork", Profile: "git"})
	require.NoError(err)
	assert.Equal(int32(2), orgALookupMints.Load(), "evicted org-a lookup token is re-minted on next lookup")

	// A broker with only personal User installations refuses contributor forks without making GitHub API calls.
	var personalOnlyCalls atomic.Int32
	personalOnlyAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		personalOnlyCalls.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(personalOnlyAPI.Close)
	personalOnlyBroker, err := NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"),
		Installations: []Installation{{
			AppID: 19, InstallationID: 25, Account: "developer-a", AccountID: 1234,
			AccountType: AccountTypeUser, PrivateKeyFile: keyUserPath,
		}},
		Accounts: []Account{{UID: 1001, GitHubUserID: 1234}},
	})
	require.NoError(err)
	personalOnlyBroker.base, err = url.Parse(personalOnlyAPI.URL + "/")
	require.NoError(err)
	personalOnlyBroker.apps = githubapp.NewClientWithBase(personalOnlyAPI.URL)
	_, err = personalOnlyBroker.Credential(t.Context(), 1001, CredentialRequest{Repository: "contributor-a/any-fork", Profile: "git"})
	require.ErrorContains(err, "not admitted")
	require.ErrorContains(personalOnlyBroker.Erase(t.Context(), 1001, "contributor-a/any-fork"), "not admitted")
	assert.Zero(personalOnlyCalls.Load(), "personal-only broker makes no API calls for forks")
}

func TestBrokerServiceAccountMultiOrg(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	keyPath := writeAppKey(t)

	var orgAContentsMinted, orgBContentsMinted, userAPICalls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch strings.ToLower(r.URL.Path) {
		case "/app/installations/23":
			_, _ = fmt.Fprint(w, `{"id":23,"app_id":17,"app_slug":"org-a-app","target_type":"Organization","account":{"id":99,"login":"org-a","type":"Organization"},"permissions":{}}`)
		case "/app/installations/24":
			_, _ = fmt.Fprint(w, `{"id":24,"app_id":18,"app_slug":"org-b-app","target_type":"Organization","account":{"id":199,"login":"org-b","type":"Organization"},"permissions":{}}`)
		case "/app/installations/25":
			userAPICalls.Add(1)
			http.NotFound(w, r)
		case "/app/installations/23/access_tokens":
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			if req.Permissions["contents"] != "" {
				orgAContentsMinted.Add(1)
			}
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: "org-a-service-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: 42, Name: req.Repositories[0]}},
				Permissions:  req.Permissions,
			}))
		case "/app/installations/24/access_tokens":
			var req githubapp.InstallationTokenRequest
			if !assert.NoError(json.UnmarshalRead(r.Body, &req)) {
				return
			}
			repoID := int64(142)
			if req.Repositories[0] == "unlisted" {
				repoID = 143
			}
			if req.Permissions["contents"] != "" {
				orgBContentsMinted.Add(1)
			}
			assert.NoError(json.MarshalWrite(w, githubapp.InstallationToken{
				Token: "org-b-service-token", ExpiresAt: time.Now().Add(time.Hour),
				Repositories: []githubapp.Repository{{ID: repoID, Name: req.Repositories[0]}},
				Permissions:  req.Permissions,
			}))
		case "/repos/org-a/project":
			_, _ = fmt.Fprint(w, `{"id":42,"name":"project","owner":{"id":99},"default_branch":"main"}`)
		case "/repos/org-b/project":
			_, _ = fmt.Fprint(w, `{"id":142,"name":"project","owner":{"id":199},"default_branch":"main"}`)
		case "/repos/org-b/unlisted":
			_, _ = fmt.Fprint(w, `{"id":143,"name":"unlisted","owner":{"id":199},"default_branch":"main"}`)
		default:
			assert.Fail("unexpected API request", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)

	broker, err := NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"),
		Installations: []Installation{
			{
				AppID: 17, InstallationID: 23, Account: "org-a", AccountID: 99,
				AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
			},
			{
				AppID: 18, InstallationID: 24, Account: "org-b", AccountID: 199,
				AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
			},
			{
				AppID: 19, InstallationID: 25, Account: "developer-a", AccountID: 1234,
				AccountType: AccountTypeUser, PrivateKeyFile: keyPath,
			},
		},
		Accounts: []Account{{
			UID: 2001, GitHubUserID: 5555, Login: "example-app[bot]", Service: true,
			WriteRepositoryIDs: []int64{42, 242}, ReadRepositoryIDs: []int64{142},
		}},
	})
	require.NoError(err)
	broker.base, err = url.Parse(api.URL + "/")
	require.NoError(err)
	broker.apps = githubapp.NewClientWithBase(api.URL)

	credA, err := broker.Credential(t.Context(), 2001, CredentialRequest{Repository: "org-a/project", Profile: "pr"})
	require.NoError(err)
	assert.True(credA.Writable)
	assert.Equal("org-a-service-token", credA.Token)
	assert.Equal(int32(1), orgAContentsMinted.Load())

	credB, err := broker.Credential(t.Context(), 2001, CredentialRequest{Repository: "org-b/project", Profile: "git"})
	require.NoError(err)
	assert.False(credB.Writable)
	assert.Equal("org-b-service-token", credB.Token)
	assert.Equal(int32(1), orgBContentsMinted.Load())

	for _, profile := range []string{"push", "pr"} {
		_, err = broker.Credential(t.Context(), 2001, CredentialRequest{Repository: "org-b/project", Profile: profile})
		require.ErrorContains(err, "read-only access", profile)
	}
	_, err = broker.Credential(t.Context(), 2001, CredentialRequest{Repository: "org-b/unlisted", Profile: "git"})
	require.ErrorContains(err, "not admitted for this service account")
	assert.Equal(int32(1), orgBContentsMinted.Load())

	_, err = broker.Credential(t.Context(), 2001, CredentialRequest{Repository: "developer-a/project", Profile: "git"})
	require.ErrorContains(err, "not admitted for this service account")
	assert.Zero(userAPICalls.Load())
}

func TestNewBrokerRejectsReadableAppKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	keyPath := writeAppKey(t)
	require.NoError(t, os.Chmod(keyPath, 0o644))
	_, err := NewBroker(BrokerConfig{
		Socket: filepath.Join(t.TempDir(), "broker.sock"), 
		Installations: []Installation{{
			AppID: 17, InstallationID: 23, Account: "example-org", AccountID: 99,
			AccountType: AccountTypeOrganization, PrivateKeyFile: keyPath,
		}},
		Accounts: []Account{{UID: 1001, GitHubUserID: 1234}},
	})
	require.ErrorContains(t, err, "read App private key")
}

// secretDir is a temp directory that passes the secret parent check under any umask.
func secretDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	return dir
}
