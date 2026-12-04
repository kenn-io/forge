package gitclone

import "go.kenn.io/forge/landedwork"

// GeneratedAttributeInput returns NUL-delimited paths for git check-attr.
func GeneratedAttributeInput(files []DiffFile) []byte {
	paths := make([]string, len(files))
	for i, file := range files {
		paths[i] = file.Path
	}
	return landedwork.GeneratedAttributeInput(paths)
}

// ParseLinguistGeneratedAttributes parses `git check-attr -z` triples.
func ParseLinguistGeneratedAttributes(out []byte) map[string]bool {
	return landedwork.ParseLinguistGeneratedAttributes(out)
}

// MarkGeneratedFiles applies Linguist metadata and local generated heuristics.
func MarkGeneratedFiles(files []DiffFile, linguistGenerated map[string]bool) {
	for i := range files {
		files[i].IsGenerated = landedwork.IsGeneratedFile(files[i].Path, linguistGenerated)
	}
}

// IsGeneratedPath recognizes generated artifacts that are useful even without
// repository-specific Linguist attributes.
func IsGeneratedPath(path string) bool {
	return landedwork.IsGeneratedPath(path)
}
