package gitclone

import (
	"bytes"
	"strconv"
	"strings"
	"unicode"

	godiff "github.com/sourcegraph/go-diff/diff"
)

// ParseRawZ parses the output of `git diff --raw -z` into file metadata.
// Returns files in output order (same order as patch output).
func ParseRawZ(data []byte) []DiffFile {
	// Split on NUL. The format is:
	//   :oldmode newmode oldhash newhash status\0path\0
	//   For renames/copies: :... R100\0oldpath\0newpath\0
	parts := bytes.Split(data, []byte{0})
	var files []DiffFile

	i := 0
	for i < len(parts) {
		part := string(parts[i])
		if !strings.HasPrefix(part, ":") {
			i++
			continue
		}

		// Parse the status letter from the end of the header.
		fields := strings.Fields(part)
		if len(fields) < 5 {
			i++
			continue
		}
		statusRaw := fields[4]
		status, isRenameOrCopy := rawStatusToString(statusRaw)

		i++ // move to path
		if i >= len(parts) {
			break
		}
		path := string(parts[i])

		var oldPath string
		if isRenameOrCopy {
			oldPath = path
			i++ // move to new path
			if i >= len(parts) {
				break
			}
			path = string(parts[i])
		}

		if oldPath == "" {
			oldPath = path
		}

		files = append(files, DiffFile{
			Path:    path,
			OldPath: oldPath,
			Status:  status,
			Raw: RawEntry{
				OldMode: strings.TrimPrefix(fields[0], ":"), NewMode: fields[1],
				OldID: fields[2], NewID: fields[3],
			},
		})
		i++
	}
	return files
}

func rawStatusToString(s string) (status string, isRenameOrCopy bool) {
	if len(s) == 0 {
		return "modified", false
	}
	switch s[0] {
	case 'A':
		return "added", false
	case 'D':
		return "deleted", false
	case 'M':
		return "modified", false
	case 'R':
		return "renamed", true
	case 'C':
		return "copied", true
	case 'T':
		return "modified", false // type change
	default:
		return "modified", false
	}
}

// ParsePatch parses unified diff patch output and merges it with
// pre-populated file metadata from ParseRawZ.
func ParsePatch(patch []byte, rawFiles []DiffFile) []DiffFile {
	fileDiffs, _ := godiff.ParseMultiFileDiffOptions(patch, godiff.ParseOptions{KeepCR: true})
	if len(fileDiffs) == 0 {
		return rawFiles
	}
	if rawFiles == nil {
		rawFiles = []DiffFile{}
	}

	pathIndex := newDiffFilePathIndex(rawFiles)
	touched := make(map[int]bool, len(fileDiffs))
	cursor := 0

	for _, fd := range fileDiffs {
		i, ok := matchFileDiff(rawFiles, pathIndex, fd)
		if !ok {
			for _, h := range fd.Hunks {
				_, cursor = parseRawHunk(patch, cursor, h)
			}
			continue
		}
		touched[i] = true

		// Detect binary from extended headers.
		for _, ext := range fd.Extended {
			if strings.HasPrefix(ext, "Binary files ") || strings.HasPrefix(ext, "GIT binary patch") {
				rawFiles[i].IsBinary = true
				break
			}
		}

		// Convert hunks directly from the raw patch bytes rather than
		// h.Body. go-diff drops the newline before a mid-hunk
		// "\ No newline at end of file" after a context line (such as in
		// `git diff -w`), merging the next line into that context line.
		for _, h := range fd.Hunks {
			hunk, nextCursor := parseRawHunk(patch, cursor, h)
			cursor = nextCursor
			for _, line := range hunk.Lines {
				switch line.Type {
				case "add":
					rawFiles[i].Additions++
				case "delete":
					rawFiles[i].Deletions++
				}
			}
			rawFiles[i].Hunks = append(rawFiles[i].Hunks, hunk)
		}
	}

	for i := range touched {
		if !rawFiles[i].IsBinary && len(rawFiles[i].Hunks) > 0 {
			rawFiles[i].Patch = buildPatch(rawFiles[i])
		}
	}

	return rawFiles
}

var noNewlineMarker = []byte(`\ No newline at end of file`)

func parseRawHunk(patch []byte, cursor int, h *godiff.Hunk) (Hunk, int) {
	hunk := Hunk{
		OldStart: int(h.OrigStartLine),
		OldCount: int(h.OrigLines),
		NewStart: int(h.NewStartLine),
		NewCount: int(h.NewLines),
		Section:  h.Section,
	}

	pos := cursor
	found := false
	for pos < len(patch) {
		line, nextPos := nextPatchLine(patch, pos)
		origStart, origLines, newStart, newLines, ok := parseHunkHeader(line)
		pos = nextPos
		if ok &&
			origStart == h.OrigStartLine &&
			origLines == h.OrigLines &&
			newStart == h.NewStartLine &&
			newLines == h.NewLines {
			found = true
			break
		}
	}
	if !found {
		return parseHunkFromGoDiffBody(h), cursor
	}

	oldNum := int(h.OrigStartLine)
	newNum := int(h.NewStartLine)
	origRem := int(h.OrigLines)
	newRem := int(h.NewLines)

	for pos < len(patch) {
		lineStart := pos
		line, nextPos := nextPatchLine(patch, pos)
		if bytes.Equal(bytes.TrimSuffix(line, []byte("\r")), noNewlineMarker) {
			if len(hunk.Lines) > 0 {
				hunk.Lines[len(hunk.Lines)-1].NoNewline = true
			}
			pos = nextPos
			continue
		}
		if origRem == 0 && newRem == 0 {
			pos = lineStart
			break
		}
		if len(line) == 0 {
			hunk.Lines = append(hunk.Lines, Line{
				Type: "context", Content: "", OldNum: oldNum, NewNum: newNum,
			})
			oldNum++
			newNum++
			origRem--
			newRem--
			pos = nextPos
			continue
		}
		switch line[0] {
		case ' ':
			hunk.Lines = append(hunk.Lines, Line{
				Type: "context", Content: string(line[1:]), OldNum: oldNum, NewNum: newNum,
			})
			oldNum++
			newNum++
			origRem--
			newRem--
			pos = nextPos
		case '+':
			hunk.Lines = append(hunk.Lines, Line{
				Type: "add", Content: string(line[1:]), NewNum: newNum,
			})
			newNum++
			newRem--
			pos = nextPos
		case '-':
			hunk.Lines = append(hunk.Lines, Line{
				Type: "delete", Content: string(line[1:]), OldNum: oldNum,
			})
			oldNum++
			origRem--
			pos = nextPos
		default:
			pos = lineStart
			return hunk, pos
		}
	}
	return hunk, pos
}

func nextPatchLine(data []byte, pos int) (line []byte, nextPos int) {
	if idx := bytes.IndexByte(data[pos:], '\n'); idx >= 0 {
		return data[pos : pos+idx], pos + idx + 1
	}
	return data[pos:], len(data)
}

func parseHunkHeader(line []byte) (origStart, origLines, newStart, newLines int32, ok bool) {
	line = bytes.TrimSuffix(line, []byte("\r"))
	rest, hasPrefix := bytes.CutPrefix(line, []byte("@@ -"))
	if !hasPrefix {
		return 0, 0, 0, 0, false
	}
	origPart, rest, hasPlus := bytes.Cut(rest, []byte(" +"))
	if !hasPlus {
		return 0, 0, 0, 0, false
	}
	newPart, _, hasEnd := bytes.Cut(rest, []byte(" @@"))
	if !hasEnd {
		return 0, 0, 0, 0, false
	}
	origStart, origLines, ok = parseHunkRange(origPart)
	if !ok {
		return 0, 0, 0, 0, false
	}
	newStart, newLines, ok = parseHunkRange(newPart)
	if !ok {
		return 0, 0, 0, 0, false
	}
	return origStart, origLines, newStart, newLines, true
}

func parseHunkRange(raw []byte) (start, count int32, ok bool) {
	startBytes, countBytes, hasComma := bytes.Cut(raw, []byte(","))
	s, err := strconv.ParseInt(string(startBytes), 10, 32)
	if err != nil {
		return 0, 0, false
	}
	if !hasComma {
		return int32(s), 1, true
	}
	c, err := strconv.ParseInt(string(countBytes), 10, 32)
	if err != nil {
		return 0, 0, false
	}
	return int32(s), int32(c), true
}

func parseHunkFromGoDiffBody(h *godiff.Hunk) Hunk {
	hunk := Hunk{
		OldStart: int(h.OrigStartLine),
		OldCount: int(h.OrigLines),
		NewStart: int(h.NewStartLine),
		NewCount: int(h.NewLines),
		Section:  h.Section,
	}
	oldNum := int(h.OrigStartLine)
	newNum := int(h.NewStartLine)
	body := h.Body
	newSideNoNewline := len(body) > 0 && body[len(body)-1] != '\n'
	bodyLines := strings.Split(string(body), "\n")
	byteOffset := 0
	for j, line := range bodyLines {
		if j == len(bodyLines)-1 && line == "" {
			continue
		}
		lineByteEnd := byteOffset + len(line) + 1
		if len(line) == 0 {
			hunk.Lines = append(hunk.Lines, Line{
				Type: "context", Content: "", OldNum: oldNum, NewNum: newNum,
			})
			oldNum++
			newNum++
			byteOffset = lineByteEnd
			continue
		}
		isLastRealLine := j == len(bodyLines)-1 ||
			(j == len(bodyLines)-2 && bodyLines[len(bodyLines)-1] == "")
		switch line[0] {
		case ' ':
			noNL := (newSideNoNewline && isLastRealLine) ||
				(h.OrigNoNewlineAt > 0 && int32(lineByteEnd) == h.OrigNoNewlineAt)
			hunk.Lines = append(hunk.Lines, Line{
				Type: "context", Content: line[1:], OldNum: oldNum, NewNum: newNum, NoNewline: noNL,
			})
			oldNum++
			newNum++
		case '+':
			noNL := newSideNoNewline && isLastRealLine
			hunk.Lines = append(hunk.Lines, Line{
				Type: "add", Content: line[1:], NewNum: newNum, NoNewline: noNL,
			})
			newNum++
		case '-':
			noNL := h.OrigNoNewlineAt > 0 && int32(lineByteEnd) == h.OrigNoNewlineAt
			hunk.Lines = append(hunk.Lines, Line{
				Type: "delete", Content: line[1:], OldNum: oldNum, NoNewline: noNL,
			})
			oldNum++
		}
		byteOffset = lineByteEnd
	}
	return hunk
}

type diffFilePathIndex struct {
	paths    map[string][]int
	oldPaths map[string][]int
}

func newDiffFilePathIndex(files []DiffFile) diffFilePathIndex {
	index := diffFilePathIndex{
		paths:    make(map[string][]int, len(files)),
		oldPaths: make(map[string][]int, len(files)),
	}
	for i, file := range files {
		if file.Path != "" {
			index.paths[file.Path] = append(index.paths[file.Path], i)
		}
		if file.OldPath != "" {
			index.oldPaths[file.OldPath] = append(index.oldPaths[file.OldPath], i)
		}
	}
	return index
}

func matchFileDiff(
	rawFiles []DiffFile,
	pathIndex diffFilePathIndex,
	fd *godiff.FileDiff,
) (int, bool) {
	oldPath, newPath := diffHeaderPaths(fd)

	if newPath != "" {
		candidates := pathIndex.paths[newPath]
		if len(candidates) == 0 {
			return 0, false
		}
		if oldPath != "" {
			exact := filterDiffFileCandidates(candidates, func(i int) bool {
				return rawFiles[i].OldPath == oldPath
			})
			if i, ok := uniqueDiffFileCandidate(exact); ok {
				return i, true
			}
			if len(exact) > 0 || candidatesHaveOldPaths(rawFiles, candidates) || oldPath != newPath {
				return 0, false
			}
		}
		return uniqueDiffFileCandidate(candidates)
	}

	if oldPath == "" {
		return 0, false
	}

	candidates := pathIndex.oldPaths[oldPath]
	if len(candidates) > 0 {
		samePath := filterDiffFileCandidates(candidates, func(i int) bool {
			return rawFiles[i].Path == oldPath
		})
		if i, ok := uniqueDiffFileCandidate(samePath); ok {
			return i, true
		}
		if len(samePath) > 0 {
			return 0, false
		}
		return uniqueDiffFileCandidate(candidates)
	}

	return uniqueDiffFileCandidate(pathIndex.paths[oldPath])
}

func filterDiffFileCandidates(
	candidates []int,
	keep func(int) bool,
) []int {
	filtered := make([]int, 0, len(candidates))
	for _, i := range candidates {
		if keep(i) {
			filtered = append(filtered, i)
		}
	}
	return filtered
}

func uniqueDiffFileCandidate(candidates []int) (int, bool) {
	if len(candidates) != 1 {
		return 0, false
	}
	return candidates[0], true
}

func candidatesHaveOldPaths(files []DiffFile, candidates []int) bool {
	for _, i := range candidates {
		if files[i].OldPath != "" {
			return true
		}
	}
	return false
}

// diffHeaderPaths returns the exact old and new paths of a patch entry, or ""
// for a side that does not exist. go-diff trims the whole ---/+++ line to drop
// the tab Git puts after a path with a space, which also drops whitespace that
// ends the path. The "diff --git" line still ends with the new path, and a
// "rename from" or "copy from" line with the old one, so take it from there.
func diffHeaderPaths(fd *godiff.FileDiff) (oldPath, newPath string) {
	var oldEnd, newEnd string
	for _, header := range fd.Extended {
		if strings.HasPrefix(header, "diff --git ") {
			oldEnd = trailingSpace(header)
			newEnd = oldEnd
		} else if from, ok := strings.CutPrefix(header, "rename from "); ok {
			oldEnd = trailingSpace(from)
		} else if from, ok := strings.CutPrefix(header, "copy from "); ok {
			oldEnd = trailingSpace(from)
		}
	}
	return normalizeDiffHeaderPath(fd.OrigName, oldEnd), normalizeDiffHeaderPath(fd.NewName, newEnd)
}

func trailingSpace(s string) string {
	return s[len(strings.TrimRightFunc(s, unicode.IsSpace)):]
}

func normalizeDiffHeaderPath(path, end string) string {
	if path == "" || path == "/dev/null" {
		return ""
	}
	// Names go-diff reads from the Git headers still have their ending.
	path = strings.TrimSuffix(path, end) + end
	if strings.HasPrefix(path, "a/") || strings.HasPrefix(path, "b/") {
		return path[2:]
	}
	return path
}
