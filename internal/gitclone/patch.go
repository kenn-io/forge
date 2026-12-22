package gitclone

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// BuildPatch returns a Git patch for file that git apply accepts. A file with
// no text hunks gets only its headers. A binary change carries no content, so
// applying it needs full blob IDs and a repository that has the new blob.
func BuildPatch(file DiffFile) string {
	if file.Status != "modified" || fileType(file.Raw.OldMode) == fileType(file.Raw.NewMode) {
		return buildPatch(file)
	}
	// Git applies a type change, such as a file replaced by a symlink, only as
	// a deletion and an addition.
	deleted, added := file, file
	deleted.Status, added.Status = "deleted", "added"
	deleted.Raw.NewID = strings.Repeat("0", len(file.Raw.OldID))
	added.Raw.OldID = strings.Repeat("0", len(file.Raw.NewID))
	deleted.Hunks, added.Hunks = nil, nil
	for _, hunk := range file.Hunks {
		if hunk.NewCount == 0 {
			deleted.Hunks = append(deleted.Hunks, hunk)
		} else {
			added.Hunks = append(added.Hunks, hunk)
		}
	}
	deleted.IsBinary = file.IsBinary && len(deleted.Hunks) == 0
	added.IsBinary = file.IsBinary && len(added.Hunks) == 0
	return buildPatch(deleted) + buildPatch(added)
}

// fileType returns the part of a Git mode that says what kind of entry it is.
func fileType(mode string) string {
	return mode[:min(3, len(mode))]
}

// buildPatch writes one patch section, the most the diff viewer reads, so it
// describes a type change with mode headers.
func buildPatch(file DiffFile) string {
	oldPath := file.OldPath
	if oldPath == "" {
		oldPath = file.Path
	}
	oldHeaderPath := "a/" + oldPath
	if file.Status == "added" {
		oldHeaderPath = "/dev/null"
	}
	newHeaderPath := "b/" + file.Path
	if file.Status == "deleted" {
		newHeaderPath = "/dev/null"
	}

	var lines []string
	lines = append(lines, "diff --git "+patchPath("a/"+oldPath)+" "+patchPath("b/"+file.Path))
	lines = append(lines, fileModeHeaders(file)...)
	if file.IsBinary {
		// Git omits these lines when only the name or mode of a binary changed.
		if file.Raw.OldID == "" || file.Raw.OldID != file.Raw.NewID {
			if file.Raw.OldID != "" {
				lines = append(lines, "index "+file.Raw.OldID+".."+file.Raw.NewID)
			}
			lines = append(lines, "Binary files "+patchPath(oldHeaderPath)+" and "+patchPath(newHeaderPath)+" differ")
		}
		return strings.Join(lines, "\n") + "\n"
	}
	if len(file.Hunks) > 0 {
		lines = append(lines, "--- "+patchPath(oldHeaderPath), "+++ "+patchPath(newHeaderPath))
	}
	for _, hunk := range file.Hunks {
		oldRange := formatPatchRange(hunk.OldStart, hunk.OldCount)
		newRange := formatPatchRange(hunk.NewStart, hunk.NewCount)
		header := "@@ -" + oldRange + " +" + newRange + " @@"
		if hunk.Section != "" {
			header += " " + hunk.Section
		}
		lines = append(lines, header)
		for _, line := range hunk.Lines {
			lines = append(lines, patchLinePrefix(line.Type)+line.Content)
			if line.NoNewline {
				lines = append(lines, `\ No newline at end of file`)
			}
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

func fileModeHeaders(file DiffFile) []string {
	switch file.Status {
	case "added":
		return []string{"new file mode " + cmp.Or(file.Raw.NewMode, "100644")}
	case "deleted":
		return []string{"deleted file mode " + cmp.Or(file.Raw.OldMode, "100644")}
	}
	var headers []string
	if file.Raw.OldMode != file.Raw.NewMode {
		headers = append(headers, "old mode "+file.Raw.OldMode, "new mode "+file.Raw.NewMode)
	}
	if file.OldPath != "" && file.OldPath != file.Path {
		switch file.Status {
		case "renamed":
			headers = append(headers, "rename from "+patchPath(file.OldPath), "rename to "+patchPath(file.Path))
		case "copied":
			headers = append(headers, "copy from "+patchPath(file.OldPath), "copy to "+patchPath(file.Path))
		}
	}
	return headers
}

// patchPath quotes path the way Git does when it could be read as patch text.
// Git reads back only its own escapes, not Go's \x and \u forms.
func patchPath(path string) string {
	if path == "/dev/null" || !needsPatchPathQuote(path) {
		return path
	}
	var quoted strings.Builder
	quoted.WriteByte('"')
	for i := range len(path) {
		switch b := path[i]; {
		case b == '"' || b == '\\':
			quoted.WriteByte('\\')
			quoted.WriteByte(b)
		case b == '\t':
			quoted.WriteString(`\t`)
		case b == '\n':
			quoted.WriteString(`\n`)
		case b == '\r':
			quoted.WriteString(`\r`)
		case b < 0x20 || b >= 0x7f:
			fmt.Fprintf(&quoted, `\%03o`, b)
		default:
			quoted.WriteByte(b)
		}
	}
	quoted.WriteByte('"')
	return quoted.String()
}

func needsPatchPathQuote(path string) bool {
	for i := range len(path) {
		switch b := path[i]; b {
		case '"', '\\':
			return true
		default:
			if b < 0x20 || b == 0x7f {
				return true
			}
		}
	}
	for _, r := range path {
		if r >= 0x80 && (unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp)) {
			return true
		}
	}
	return false
}

func formatPatchRange(start, count int) string {
	if count == 1 {
		return strconv.Itoa(start)
	}
	return strconv.Itoa(start) + "," + strconv.Itoa(count)
}

func patchLinePrefix(lineType string) string {
	switch lineType {
	case "add":
		return "+"
	case "delete":
		return "-"
	default:
		return " "
	}
}
