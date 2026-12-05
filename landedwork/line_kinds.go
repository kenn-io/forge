package landedwork

import (
	"bytes"
	"path"
	"path/filepath"
	"strings"
)

// LineCounts are the lines a diff adds and deletes.
type LineCounts struct {
	Additions int `json:"additions"`
	Deletions int `json:"deletions"`
}

// LineKinds are a diff's changed lines by the kind of file they are in, so
// a reader can tell how much of a change is code.
type LineKinds struct {
	Code      LineCounts `json:"code" doc:"Lines in source code, build and dependency manifests, configuration, and every other file not counted below."`
	Docs      LineCounts `json:"docs" doc:"Lines in prose files: Markdown, reStructuredText, AsciiDoc, and plain text other than build and dependency files such as requirements.txt."`
	Data      LineCounts `json:"data" doc:"Lines in data files: JSON, JSON Lines, CSV, TSV, SVG, and test snapshots, other than manifests and configuration such as package.json and tsconfig.json."`
	Generated LineCounts `json:"generated" doc:"Lines in generated files and lockfiles, as the diff view marks them."`
}

// LineKind names the bucket a changed file's lines fall into.
type LineKind string

const (
	LineKindCode      LineKind = "code"
	LineKindDocs      LineKind = "docs"
	LineKindData      LineKind = "data"
	LineKindGenerated LineKind = "generated"
)

// FileLines is one changed file's path, line counts, and generated status.
type FileLines struct {
	Path        string
	Additions   int
	Deletions   int
	IsGenerated bool
}

var docsExtensions = map[string]bool{
	".adoc": true, ".markdown": true, ".md": true, ".mdx": true, ".rst": true, ".txt": true,
}

var dataExtensions = map[string]bool{
	".csv": true, ".json": true, ".jsonl": true, ".ndjson": true, ".snap": true, ".svg": true, ".tsv": true,
}

// codeNames are build, dependency, and configuration files that docs or
// data extensions would otherwise claim.
var codeNames = []string{
	".eslintrc.json", "CMakeLists.txt", "app.json", "biome.json", "composer.json",
	"constraints*.txt", "deno.json", "jsconfig*.json", "package.json",
	"renovate.json", "requirements*.txt", "tsconfig*.json", "vercel.json",
}

var generatedBasenames = map[string]bool{
	"bun.lock":            true,
	"bun.lockb":           true,
	"cargo.lock":          true,
	"composer.lock":       true,
	"deno.lock":           true,
	"flake.lock":          true,
	"gemfile.lock":        true,
	"go.sum":              true,
	"gradle.lockfile":     true,
	"mix.lock":            true,
	"npm-shrinkwrap.json": true,
	"package-lock.json":   true,
	"pipfile.lock":        true,
	"pnpm-lock.yaml":      true,
	"poetry.lock":         true,
	"pubspec.lock":        true,
	".terraform.lock.hcl": true,
	"terraform.lock.hcl":  true,
	"uv.lock":             true,
	"yarn.lock":           true,
}

var generatedSuffixes = []string{
	".lock",
	".lock.json",
	".lock.yaml",
	".lock.yml",
}

func isCodeName(name string) bool {
	for _, pattern := range codeNames {
		if matched, _ := path.Match(pattern, name); matched {
			return true
		}
	}
	return false
}

// ClassifyLineKind classifies a file path into code, docs, data, or generated.
// A file marked generated is generated whatever its name.
func ClassifyLineKind(filePath string, isGenerated bool) LineKind {
	if isGenerated {
		return LineKindGenerated
	}
	slash := filepath.ToSlash(filePath)
	if isCodeName(path.Base(slash)) {
		return LineKindCode
	}
	extension := strings.ToLower(path.Ext(slash))
	switch {
	case docsExtensions[extension]:
		return LineKindDocs
	case dataExtensions[extension]:
		return LineKindData
	default:
		return LineKindCode
	}
}

// CountLineKinds totals files' changed lines by kind. A file marked generated
// is generated whatever its name.
func CountLineKinds(files []FileLines) LineKinds {
	var kinds LineKinds
	for _, file := range files {
		var counts *LineCounts
		switch ClassifyLineKind(file.Path, file.IsGenerated) {
		case LineKindCode:
			counts = &kinds.Code
		case LineKindGenerated:
			counts = &kinds.Generated
		case LineKindDocs:
			counts = &kinds.Docs
		case LineKindData:
			counts = &kinds.Data
		}
		if counts == nil {
			counts = &kinds.Code
		}
		counts.Additions += file.Additions
		counts.Deletions += file.Deletions
	}
	return kinds
}

// GeneratedAttributeInput returns NUL-delimited unique paths for
// `git check-attr -z --stdin linguist-generated`.
func GeneratedAttributeInput(paths []string) []byte {
	var input bytes.Buffer
	seen := make(map[string]bool, len(paths))
	for _, filePath := range paths {
		if filePath == "" || seen[filePath] {
			continue
		}
		seen[filePath] = true
		input.WriteString(filePath)
		input.WriteByte(0)
	}
	return input.Bytes()
}

// ParseLinguistGeneratedAttributes parses `git check-attr -z` triples.
func ParseLinguistGeneratedAttributes(out []byte) map[string]bool {
	parts := bytes.Split(out, []byte{0})
	generated := make(map[string]bool)
	for i := 0; i+2 < len(parts); i += 3 {
		filePath := string(parts[i])
		attr := string(parts[i+1])
		value := string(parts[i+2])
		if filePath == "" || attr != "linguist-generated" {
			continue
		}
		if value == "unspecified" {
			continue
		}
		generated[filePath] = value == "set" || value == "true"
	}
	return generated
}

// IsGeneratedFile reports whether filePath is generated, honoring explicit
// linguist-generated attributes before falling back to local path heuristics.
func IsGeneratedFile(filePath string, linguistGenerated map[string]bool) bool {
	if generated, ok := linguistGenerated[filePath]; ok {
		return generated
	}
	return IsGeneratedPath(filePath)
}

// IsGeneratedPath recognizes generated artifacts that are useful even without
// repository-specific Linguist attributes.
func IsGeneratedPath(filePath string) bool {
	base := strings.ToLower(path.Base(filepath.ToSlash(filePath)))
	if generatedBasenames[base] {
		return true
	}
	for _, suffix := range generatedSuffixes {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return false
}
