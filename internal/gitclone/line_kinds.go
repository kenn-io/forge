package gitclone

import "go.kenn.io/forge/landedwork"

// LineCounts are the lines a diff adds and deletes.
type LineCounts = landedwork.LineCounts

// LineKinds are a diff's changed lines by the kind of file they are in, so
// a reader can tell how much of a change is code.
type LineKinds = landedwork.LineKinds

// CountLineKinds totals files' changed lines by kind. A file the diff view
// marks generated is generated whatever its name.
func CountLineKinds(files []DiffFile) LineKinds {
	stats := make([]landedwork.FileLines, len(files))
	for i, file := range files {
		stats[i] = landedwork.FileLines{
			Path:        file.Path,
			Additions:   file.Additions,
			Deletions:   file.Deletions,
			IsGenerated: file.IsGenerated,
		}
	}
	return landedwork.CountLineKinds(stats)
}
