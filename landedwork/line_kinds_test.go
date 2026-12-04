package landedwork

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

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
