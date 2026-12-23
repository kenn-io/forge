package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/platform"
)

func TestGetItemDiffSummaryUsesBackendWithoutReturningPatches(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	var got ItemIdentity
	calls := 0
	var includePatches bool
	backend := &fakeBackend{getPullDiffFn: func(_ context.Context, item ItemIdentity, patches bool) (Diff, error) {
		got = item
		calls++
		includePatches = patches
		return Diff{SHAs: db.DiffSHAs{DiffHeadSHA: "head", DiffBaseSHA: "base", MergeBaseSHA: "ancestor"}, Stale: true, Files: []DiffFile{
			{
				Path: "internal/db/queries.go", Status: "modified",
				Additions: 8, Deletions: 3, Patch: "must not leak",
			},
			{
				Path: "assets/logo.png", OldPath: "assets/old-logo.png",
				Status: "renamed", IsBinary: true,
			},
		}}, nil
	}}
	s := newMCPTestServer(t, backend)

	out, err := s.getItemDiff(t.Context(), getItemDiffInput{
		Item: itemRefInput{Type: "pr", Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 42},
	})

	require.NoError(err)
	assert.Equal(ItemIdentity{Type: "pr", Provider: "github", PlatformHost: "github.com", RepoKey: platform.RepositoryIDKey(1001), Owner: "acme", Name: "widget", Number: 42}, got)
	assert.Equal(1, calls)
	assert.False(includePatches)
	assert.Equal("head", out.DiffHeadSHA)
	assert.Equal("base", out.DiffBaseSHA)
	assert.Equal("ancestor", out.MergeBaseSHA)
	assert.True(out.Stale)
	assert.Equal(8, out.TotalAdditions)
	assert.Equal(3, out.TotalDeletions)
	assert.True(out.Files[1].IsBinary)
	raw, err := json.Marshal(out)
	require.NoError(err)
	assert.NotContains(string(raw), "must not leak")
	assert.NotContains(string(raw), `"diff_file"`)
}

func TestGetItemDiffEmitWritesOneBackendSnapshotAndOverwrites(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	calls := 0
	backend := &fakeBackend{getPullDiffFn: func(_ context.Context, _ ItemIdentity, patches bool) (Diff, error) {
		assert.True(patches)
		calls++
		if calls == 1 {
			return Diff{SHAs: db.DiffSHAs{DiffHeadSHA: "old"}, Stale: true, Files: []DiffFile{
				{
					Path: "src/renamed.go", Status: "renamed", Additions: 1, Deletions: 1,
					Patch: "diff --git a/src/old.go b/src/renamed.go\nrename from src/old.go\nrename to src/renamed.go\n",
				},
				{
					Path: "assets/logo.png", Status: "modified", IsBinary: true,
					Patch: "diff --git a/assets/logo.png b/assets/logo.png\nBinary files differ\n",
				},
			}}, nil
		}
		return Diff{SHAs: db.DiffSHAs{DiffHeadSHA: "new"}, Files: []DiffFile{{
			Path: "src/new.go", Status: "added", Additions: 1,
			Patch: "diff --git a/src/new.go b/src/new.go\nnew file mode 100644\n",
		}}}, nil
	}}
	s := newMCPTestServer(t, backend)
	input := getItemDiffInput{
		Item: itemRefInput{
			Type: "pr", Provider: "gitlab", PlatformRepoID: 2001, PlatformHost: "git.example.test",
			Owner: "group/sub", Name: "project", Number: 42,
		},
		EmitDiffFile: true,
	}

	first, err := s.getItemDiff(t.Context(), input)
	require.NoError(err)
	require.NotNil(first.DiffFile)
	firstData, err := os.ReadFile(first.DiffFile.Path)
	require.NoError(err)
	assert.Equal(2, strings.Count(string(firstData), "diff --git "))
	info, err := os.Stat(first.DiffFile.Path)
	require.NoError(err)
	assert.Equal(os.FileMode(0o600), info.Mode().Perm())

	second, err := s.getItemDiff(t.Context(), input)
	require.NoError(err)
	require.NotNil(second.DiffFile)
	assert.Equal(2, calls)
	assert.Equal("old", first.DiffHeadSHA)
	assert.Equal("new", second.DiffHeadSHA)
	assert.Equal(first.DiffFile.Path, second.DiffFile.Path)
	secondData, err := os.ReadFile(second.DiffFile.Path)
	require.NoError(err)
	assert.Equal(fmt.Sprintf("%x", sha256.Sum256(firstData)), first.DiffFile.SHA256)
	assert.Equal(fmt.Sprintf("%x", sha256.Sum256(secondData)), second.DiffFile.SHA256)
	assert.Equal("diff --git a/src/new.go b/src/new.go\nnew file mode 100644\n", string(secondData))
}

func TestGetItemDiffClassifiesUnavailableIdentityAndLocalFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "unavailable",
			err:  &Error{Kind: "not_found", Code: "notFound", Message: "diff not available"},
			want: "diff_unavailable",
		},
		{
			name: "missing identity",
			err:  &Error{Kind: "not_found", Code: "pullNotFound", Message: "pull request not found"},
			want: "not_found",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &fakeBackend{getPullDiffFn: func(context.Context, ItemIdentity, bool) (Diff, error) {
				return Diff{}, tt.err
			}}
			s := newMCPTestServer(t, backend)
			_, err := s.getItemDiff(t.Context(), getItemDiffInput{
				Item: itemRefInput{Type: "pr", Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 42},
			})
			assertBackendErrorKind(t, err, tt.want)
		})
	}

	s := newMCPTestServer(t, &fakeBackend{})
	_, err := s.getItemDiff(t.Context(), getItemDiffInput{
		Item: itemRefInput{Type: "issue", Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 7},
	})
	assertBackendErrorKind(t, err, "invalid_request")
}

func TestGetItemDiffRejectsOversizedTempFile(t *testing.T) {
	t.Parallel()
	backend := &fakeBackend{getPullDiffFn: func(context.Context, ItemIdentity, bool) (Diff, error) {
		return Diff{Files: []DiffFile{{
			Path: "big.txt", Patch: "diff --git a/big.txt b/big.txt\n" + strings.Repeat("x", (10<<20)+1),
		}}}, nil
	}}
	s := newMCPTestServer(t, backend)

	_, err := s.getItemDiff(t.Context(), getItemDiffInput{
		Item:         itemRefInput{Type: "pr", Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 2},
		EmitDiffFile: true,
	})

	assertBackendErrorKind(t, err, "diff_too_large")
	assert.Nil(t, s.diffs)
}

func TestGetItemDiffRejectsFileLargerThanConfiguredCache(t *testing.T) {
	t.Parallel()
	backend := &fakeBackend{getPullDiffFn: func(context.Context, ItemIdentity, bool) (Diff, error) {
		return Diff{Files: []DiffFile{{
			Path: "bounded.txt", Patch: "diff --git a/bounded.txt b/bounded.txt\n" + strings.Repeat("x", 64),
		}}}, nil
	}}
	s, err := New(Options{Backend: backend, Version: "test", DiffCacheBytes: 64})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })

	_, err = s.getItemDiff(t.Context(), getItemDiffInput{
		Item: itemRefInput{
			Type: "pr", Provider: "github", PlatformRepoID: 1001, Owner: "acme", Name: "widget", Number: 2,
		},
		EmitDiffFile: true,
	})

	assertBackendErrorKind(t, err, "diff_too_large")
}

func TestDiffFileNameCanonicalizesAndSeparatesIdentities(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	omittedHost := diffFileName(ItemIdentity{
		Type: "pr", Provider: "gh", RepoKey: platform.RepositoryIDKey(1001),
		Owner: "Acme", Name: "Widget", Number: 7,
	})
	explicitHost := diffFileName(ItemIdentity{
		Type: "pr", Provider: "github", RepoKey: platform.RepositoryIDKey(1001), PlatformHost: "GITHUB.COM",
		Owner: "acme", Name: "widget", Number: 7,
	})
	collisionCandidate := diffFileName(ItemIdentity{
		Type: "pr", Provider: "github", RepoKey: platform.RepositoryIDKey(1001), Owner: "acme_widget", Name: "x", Number: 7,
	})
	forgejoUpper := diffFileName(ItemIdentity{
		Type: "pr", Provider: "forgejo", RepoKey: platform.RepositoryIDKey(3001), PlatformHost: "forge.example.test",
		Owner: "Team", Name: "Widget", Number: 7,
	})
	forgejoLower := diffFileName(ItemIdentity{
		Type: "pr", Provider: "forgejo", RepoKey: platform.RepositoryIDKey(3001), PlatformHost: "forge.example.test",
		Owner: "team", Name: "widget", Number: 7,
	})
	giteaUpper := diffFileName(ItemIdentity{
		Type: "pr", Provider: "gitea", RepoKey: platform.RepositoryIDKey(4001), PlatformHost: "git.example.test",
		Owner: "Team", Name: "Widget", Number: 7,
	})
	giteaLower := diffFileName(ItemIdentity{
		Type: "pr", Provider: "gitea", RepoKey: platform.RepositoryIDKey(4001), PlatformHost: "git.example.test",
		Owner: "team", Name: "widget", Number: 7,
	})
	assert.Equal(omittedHost, explicitHost)
	assert.NotEqual(omittedHost, collisionCandidate)
	assert.NotEqual(forgejoUpper, forgejoLower)
	assert.NotEqual(giteaUpper, giteaLower)
	assert.NotContains(omittedHost, "/")
	assert.LessOrEqual(len(omittedHost), maxMCPDiffFileNameBytes)
	assert.True(strings.HasSuffix(omittedHost, ".diff"))
}

func TestDiffFileStoreEvictsLeastRecentlyRequestedFiles(t *testing.T) {
	t.Parallel()
	assert := assert.New(t)
	require := require.New(t)
	store, err := newDiffFileStore(8)
	require.NoError(err)
	t.Cleanup(func() { require.NoError(store.Close()) })

	firstPath, _, err := store.write("first.diff", []byte("1111"))
	require.NoError(err)
	secondPath, _, err := store.write("second.diff", []byte("2222"))
	require.NoError(err)
	refreshedPath, _, err := store.write("first.diff", []byte("1111"))
	require.NoError(err)
	assert.Equal(firstPath, refreshedPath)
	thirdPath, _, err := store.write("third.diff", []byte("3333"))
	require.NoError(err)

	_, err = os.Stat(firstPath)
	require.NoError(err)
	_, err = os.Stat(secondPath)
	assert.True(os.IsNotExist(err), "expected least recently requested diff to be evicted, got %v", err)
	_, err = os.Stat(thirdPath)
	require.NoError(err)
}

func TestDiffFileStoreRejectsFileLargerThanCache(t *testing.T) {
	t.Parallel()
	store, err := newDiffFileStore(4)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })

	_, _, err = store.write("large.diff", []byte("12345"))

	require.Error(t, err)
	assert.ErrorContains(t, err, "exceeds MCP diff cache")
}

func TestDiffFileStoreCloseRemovesDirectory(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	store, err := newDiffFileStore(64)
	require.NoError(err)
	path, _, err := store.write("one.diff", []byte("diff --git a/a b/a\n"))
	require.NoError(err)
	require.NoError(store.Close())
	_, err = os.Stat(filepath.Dir(path))
	assert.True(t, os.IsNotExist(err), "expected temp dir to be removed, got %v", err)
}

func assertBackendErrorKind(t *testing.T, err error, kind string) {
	t.Helper()
	var backendErr *Error
	require.ErrorAs(t, err, &backendErr, "expected Error, got %T", err)
	assert.Equal(t, kind, backendErr.Kind)
}
