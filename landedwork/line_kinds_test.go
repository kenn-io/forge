package landedwork

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCountLineKinds(t *testing.T) {
	t.Parallel()
	files := []FileLines{
		{Path: "cmd/server/main.go", Additions: 10, Deletions: 2},
		{Path: "deploy/config.yaml", Additions: 3, Deletions: 1},
		// Manifests and build files count as code despite data or docs extensions.
		{Path: "web/package.json", Additions: 2, Deletions: 1},
		{Path: "web/tsconfig.build.json", Additions: 1},
		{Path: "requirements-dev.txt", Additions: 1, Deletions: 1},
		{Path: "native/CMakeLists.txt", Additions: 4},
		{Path: "docs/Guide.MD", Additions: 20, Deletions: 5},
		{Path: "NOTES.txt", Additions: 1},
		{Path: "testdata/events.jsonl", Additions: 400, Deletions: 100},
		{Path: "web/icon.svg", Additions: 30},
		// The generated mark wins over a data extension.
		{Path: "api/schema.json", IsGenerated: true, Additions: 900, Deletions: 800},
		{Path: "package-lock.json", IsGenerated: true, Additions: 50, Deletions: 40},
		{Path: "assets/logo.png"},
	}

	assert.Equal(t, LineKinds{
		Code:      LineCounts{Additions: 21, Deletions: 5},
		Docs:      LineCounts{Additions: 21, Deletions: 5},
		Data:      LineCounts{Additions: 430, Deletions: 100},
		Generated: LineCounts{Additions: 950, Deletions: 840},
	}, CountLineKinds(files))
}

func TestClassifyLineKind(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path      string
		generated bool
		want      LineKind
	}{
		{path: "cmd/app/main.go", want: LineKindCode},
		{path: "web/package.json", want: LineKindCode},
		{path: "docs/README.md", want: LineKindDocs},
		{path: "fixtures/data.json", want: LineKindData},
		{path: "fixtures/data.json", generated: true, want: LineKindGenerated},
		{path: "web/package.json", generated: true, want: LineKindGenerated},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, ClassifyLineKind(tc.path, tc.generated), tc.path)
	}
}

func TestGeneratedAttributeInputDeduplicatesAndSkipsEmpty(t *testing.T) {
	t.Parallel()
	got := GeneratedAttributeInput([]string{"", "dist/api.ts", "src/app.ts", "dist/api.ts"})
	assert.Equal(t, []byte("dist/api.ts\x00src/app.ts\x00"), got)
}

func TestParseLinguistGeneratedAttributes(t *testing.T) {
	t.Parallel()
	attrs := ParseLinguistGeneratedAttributes([]byte(
		"dist/api.ts\x00linguist-generated\x00set\x00" +
			"gen/schema.go\x00linguist-generated\x00true\x00" +
			"bun.lock\x00linguist-generated\x00unset\x00" +
			"go.sum\x00linguist-generated\x00false\x00" +
			"src/app.ts\x00linguist-generated\x00unspecified\x00",
	))
	assert.Equal(t, map[string]bool{
		"dist/api.ts":   true,
		"gen/schema.go": true,
		"bun.lock":      false,
		"go.sum":        false,
	}, attrs)
}

func TestIsGeneratedFileHonorsExplicitLinguistOverride(t *testing.T) {
	t.Parallel()
	attrs := map[string]bool{
		"dist/api.ts": true,
		"bun.lock":    false,
	}
	assert.True(t, IsGeneratedFile("dist/api.ts", attrs))
	assert.False(t, IsGeneratedFile("bun.lock", attrs))
	assert.True(t, IsGeneratedFile("go.sum", attrs))
	assert.True(t, IsGeneratedFile("deps/custom.lock.yaml", attrs))
	assert.False(t, IsGeneratedFile("src/app.ts", attrs))
}
