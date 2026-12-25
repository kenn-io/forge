package docs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/kit/search/textmatch/textmatchtest"
)

func newCrossFolderRegistry(t *testing.T) *Registry {
	t.Helper()
	rootA := t.TempDir()
	rootB := t.TempDir()
	must := func(root, rel, body string) {
		require := require.New(t)
		full := filepath.Join(root, rel)
		require.NoError(os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(os.WriteFile(full, []byte(body), 0o644))
	}
	must(rootA, "README.md", "# Notes\n\nWelcome to budget planning.\n")
	must(rootA, "Daily/2026-05-15.md", "# 2026-05-15\n\nmet with team about the budget\n")
	must(rootA, "Daily/2026-05-14.md", "# 2026-05-14\n\nunrelated notes\n")
	must(rootB, "index.md", "# Engineering\n\nNo finance words here.\n")
	must(rootB, "decisions/budget.md", "# Budget decision\n\nThe project cost.\n")
	return NewRegistry([]config.DocFolder{
		{ID: "notes", Name: "Notes", Path: rootA},
		{ID: "eng", Name: "Engineering", Path: rootB},
	})
}

func TestSearchAllReturnsHitsAcrossFolders(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	r := newCrossFolderRegistry(t)
	res, err := r.SearchAll(t.Context(), "budget", 50)
	require.NoError(err)
	require.NotEmpty(res.Hits, "expected at least one hit")

	byPath := map[string]CrossFolderHit{}
	for _, h := range res.Hits {
		byPath[h.Folder+"/"+h.RelPath] = h
	}

	// Filename hit on Engineering/decisions/budget.md - should be hit_type
	// "filename" (and may also carry the body snippet attached).
	bk, ok := byPath["eng/decisions/budget.md"]
	require.True(ok, "missing eng/decisions/budget.md hit")
	assert.Equal("filename", bk.HitType)

	// Body-only hits - README and the matching daily file in Notes.
	for _, key := range []string{"notes/README.md", "notes/Daily/2026-05-15.md"} {
		h, ok := byPath[key]
		if !assert.True(ok, "missing hit for %s", key) {
			continue
		}
		assert.Equal("body", h.HitType, "%s HitType", key)
		assert.NotZero(h.Line, "%s missing Line", key)
		assert.NotNil(h.Snippet, "%s missing Snippet", key)
	}

	// The file with no match must not appear.
	_, ok = byPath["notes/Daily/2026-05-14.md"]
	assert.False(ok, "Daily/2026-05-14.md should not match")
}

func TestSearchAllRankingBuckets(t *testing.T) {
	root := t.TempDir()
	must := func(rel, body string) {
		require := require.New(t)
		full := filepath.Join(root, rel)
		require.NoError(os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(os.WriteFile(full, []byte(body), 0o644))
	}
	// filename hit (exact stem == "budget")
	must("budget.md", "unrelated body\n")
	// body-only hit
	must("notes.md", "we mentioned budget here\n")
	r := NewRegistry([]config.DocFolder{{ID: "f", Name: "F", Path: root}})

	res, err := r.SearchAll(t.Context(), "budget", 50)

	require.NoError(t, err)
	require.Len(t, res.Hits, 2)
	assert := assert.New(t)
	assert.Equal("filename", res.Hits[0].HitType, "bucket should beat score")
	assert.Equal("body", res.Hits[1].HitType)
}

func TestSearchAllOneRowPerFile(t *testing.T) {
	root := t.TempDir()
	// Same file matches both name (substring) AND body - must produce
	// exactly one hit with HitType=filename and a snippet attached.
	full := filepath.Join(root, "budget-notes.md")
	require := require.New(t)
	require.NoError(os.WriteFile(full, []byte("budget budget budget\n"), 0o644))
	r := NewRegistry([]config.DocFolder{{ID: "f", Name: "F", Path: root}})
	res, err := r.SearchAll(t.Context(), "budget", 50)
	require.NoError(err)
	require.Len(res.Hits, 1)
	h := res.Hits[0]
	assert.Equal(t, "filename", h.HitType)
	assert.NotNil(t, h.Snippet, "snippet should be attached to the filename hit")
}

func TestSearchAllTruncationProbe(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	for i := range 5 {
		full := filepath.Join(root, fmt.Sprintf("note-%d.md", i))
		require.NoError(os.WriteFile(full, []byte("budget"), 0o644))
	}
	r := NewRegistry([]config.DocFolder{{ID: "f", Name: "F", Path: root}})

	// limit=3 -> 3 hits returned + Truncated=true.
	res, err := r.SearchAll(t.Context(), "budget", 3)
	require.NoError(err)
	assert := assert.New(t)
	assert.Len(res.Hits, 3)
	assert.True(res.Truncated, "Truncated should be true when more hits existed than limit")

	// limit=10 -> all 5 returned + Truncated=false.
	res2, _ := r.SearchAll(t.Context(), "budget", 10)
	assert.Len(res2.Hits, 5)
	assert.False(res2.Truncated)
}

func TestSearchAllPerFolderWarning(t *testing.T) {
	require := require.New(t)
	rootGood := t.TempDir()
	require.NoError(os.WriteFile(filepath.Join(rootGood, "ok.md"), []byte("budget"), 0o644))
	r := NewRegistry([]config.DocFolder{
		{ID: "good", Name: "Good", Path: rootGood},
		{ID: "gone", Name: "Gone", Path: filepath.Join(t.TempDir(), "does-not-exist")},
	})
	res, err := r.SearchAll(t.Context(), "budget", 50)
	require.NoError(err, "partial failure shouldn't be a hard error")
	assert := assert.New(t)
	assert.Len(res.Hits, 1, "good folder still scans")
	if assert.NotEmpty(res.Warnings) {
		assert.Contains(res.Warnings[0], "Gone")
	}
}

func TestSearchAllAllFoldersFailedReturnsError(t *testing.T) {
	r := NewRegistry([]config.DocFolder{
		{ID: "a", Name: "A", Path: filepath.Join(t.TempDir(), "missing-a")},
		{ID: "b", Name: "B", Path: filepath.Join(t.TempDir(), "missing-b")},
	})
	_, err := r.SearchAll(t.Context(), "budget", 50)
	require.Error(t, err, "expected error when every folder fails")
}

func TestSearchAllContextCancellation(t *testing.T) {
	r := newCrossFolderRegistry(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // cancel before calling
	res, err := r.SearchAll(ctx, "budget", 50)
	assert.NoError(t, err, "cancelled SearchAll should return cleanly")
	// We don't assert hit count - the goroutines may have raced past the
	// first ctx check. The important thing is no panic, no hang.
	_ = res
}

func TestSearchAllEmptyQueryReturnsEmpty(t *testing.T) {
	r := newCrossFolderRegistry(t)
	res, err := r.SearchAll(t.Context(), "  ", 50)
	require.NoError(t, err)
	assert.Empty(t, res.Hits, "whitespace-only query")
}

// An in-folder .md symlink whose target lives outside the registered
// folder must not produce a body snippet - same containment rule
// ReadFile enforces. Without the resolve() check the scanner could
// leak text from anywhere the daemon process can read.
func TestSearchAllSymlinkEscapeIsContained(t *testing.T) {
	require := require.New(t)
	folderRoot := t.TempDir()
	outsideRoot := t.TempDir()
	// External file the symlink will point at.
	outsidePath := filepath.Join(outsideRoot, "secret.md")
	require.NoError(os.WriteFile(outsidePath, []byte("# secret\n\nhighly classified budget data\n"), 0o644))
	// Symlink inside the folder root pointing to the external file.
	linkPath := filepath.Join(folderRoot, "looks-inside.md")
	if err := os.Symlink(outsidePath, linkPath); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	// Plus one legitimate in-folder file so the test exercises a real hit
	// existing alongside the rejected symlink.
	require.NoError(os.WriteFile(filepath.Join(folderRoot, "ok.md"), []byte("# ok\n\nbudget item\n"), 0o644))
	r := NewRegistry([]config.DocFolder{{ID: "notes", Name: "Notes", Path: folderRoot}})

	res, err := r.SearchAll(t.Context(), "budget", 50)
	require.NoError(err)
	for _, h := range res.Hits {
		assert.NotEqual(t, "looks-inside.md", h.RelPath, "symlink escape was not contained: %+v", h)
	}
}

func TestSearchFindsGreekWordEndingInEitherSigma(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"ΦΩΣ.md":   "unrelated\n",
		"note.md":  "intro\nτο ΦΩΣ εδώ\n",
		"other.md": "ΦΩΝ\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(body), 0o644))
	}
	r := NewRegistry([]config.DocFolder{{ID: "notes", Name: "Notes", Path: root}})

	for _, query := range []string{"ΦΩΣ", "φωσ", "φως"} {
		t.Run(query, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)

			names, err := r.Search("notes", query, 0)
			require.NoError(err)
			require.Len(names, 1)
			assert.Equal("ΦΩΣ.md", names[0].Name)

			all, err := r.SearchAll(t.Context(), query, 10)
			require.NoError(err)
			require.Len(all.Hits, 2)
			assert.Equal("ΦΩΣ.md", all.Hits[0].Name)
			assert.Equal("filename", all.Hits[0].HitType)
			assert.Equal("note.md", all.Hits[1].Name)
			assert.Equal(2, all.Hits[1].Line)
			require.NotNil(all.Hits[1].Snippet)
			assert.Equal([]SnippetRange{{Start: 3, End: 6}}, all.Hits[1].Snippet.Matches)
		})
	}
}

func TestSearchFollowsTextMatchExamples(t *testing.T) {
	for _, example := range textmatchtest.Examples() {
		t.Run(fmt.Sprintf("%+q in %+q", example.Query, example.Text), func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			byName, byBody := t.TempDir(), t.TempDir()
			require.NoError(os.WriteFile(filepath.Join(byName, example.Text+".md"), nil, 0o644))
			require.NoError(os.WriteFile(filepath.Join(byBody, "_.md"), []byte(example.Text+"\n"), 0o644))
			r := NewRegistry([]config.DocFolder{
				{ID: "names", Name: "Names", Path: byName},
				{ID: "bodies", Name: "Bodies", Path: byBody},
			})

			names, err := r.Search("names", example.Query, 0)
			require.NoError(err)
			assert.Equal(example.Match, len(names) == 1, "file name")

			all, err := r.SearchAll(t.Context(), example.Query, 10)
			require.NoError(err)
			assert.Equal(example.Match, slices.ContainsFunc(all.Hits, func(hit CrossFolderHit) bool {
				return hit.Folder == "bodies" && hit.Snippet != nil && len(hit.Snippet.Matches) > 0
			}), "body")
		})
	}
}

func TestSearchAllHighlightsCharactersThatFoldToAnotherLength(t *testing.T) {
	tests := []struct {
		name  string
		line  string
		query string
		want  []SnippetRange
	}{
		{"sharp s spelled out", "die Straße endet", "STRASSE", []SnippetRange{{Start: 4, End: 10}}},
		{"sharp s before the match", "große Straße heute", "heute", []SnippetRange{{Start: 13, End: 18}}},
		{"part of a sharp s is marked once", "aß b", "s", []SnippetRange{{Start: 1, End: 2}}},
		{"dotted capital I found by i", "in İstanbul now", "istanbul", []SnippetRange{{Start: 3, End: 11}}},
		{"dotted capital I before the match", "İİ budget", "BUDGET", []SnippetRange{{Start: 3, End: 9}}},
		{"combining accent before the match", "cafe\u0301 budget", "budget", []SnippetRange{{Start: 6, End: 12}}},
		{"combining accent inside the match", "un CAFE\u0301 noir", "cafe\u0301", []SnippetRange{{Start: 3, End: 8}}},
		{"match resumes after a whole sharp s", "sßs", "ss", []SnippetRange{{Start: 0, End: 2}}},
		{"plain letters mark an accented word", "un caf\u00e9 noir", "cafe", []SnippetRange{{Start: 3, End: 7}}},
		{"plain letters mark a decomposed accent", "un cafe\u0301 noir", "cafe", []SnippetRange{{Start: 3, End: 8}}},
		{"plain letters find every match", "Budget, BUDGET", "budget", []SnippetRange{{Start: 0, End: 6}, {Start: 8, End: 14}}},
		{"adjacent matches stay separate", "ΣςσΣ", "σς", []SnippetRange{{Start: 0, End: 2}, {Start: 2, End: 4}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require := require.New(t)
			root := t.TempDir()
			require.NoError(os.WriteFile(filepath.Join(root, "note.md"), []byte("---\n"+tt.line+"\n"), 0o644))
			r := NewRegistry([]config.DocFolder{{ID: "notes", Name: "Notes", Path: root}})

			res, err := r.SearchAll(t.Context(), tt.query, 10)
			require.NoError(err)
			require.Len(res.Hits, 1)
			require.NotNil(res.Hits[0].Snippet)
			assert := assert.New(t)
			assert.Equal(2, res.Hits[0].Line)
			assert.Equal(tt.line, res.Hits[0].Snippet.Text)
			assert.Equal(tt.want, res.Hits[0].Snippet.Matches)
		})
	}
}
