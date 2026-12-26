package gitclone

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// ErrTooLarge is returned when a requested blob exceeds the caller's limit.
var ErrTooLarge = errors.New("git blob too large")

// DiffFiles returns file metadata (path, status, renames) without patch
// content. It combines git diff --raw and --numstat, which is much faster
// than a full patch diff for large PRs.
func (m *Manager) DiffFiles(
	ctx context.Context,
	platform, host, owner, name, mergeBase, headSHA string,
) ([]DiffFile, error) {
	clonePath, err := m.clonePathForContext(ctx, platform, host, owner, name)
	if err != nil {
		return nil, err
	}
	// A repository that sync does not clone, such as an archived one, has no
	// clone to read. Git reports that as a failure to start, so name it here.
	if _, err := os.Stat(filepath.Join(clonePath, "HEAD")); errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: no clone of %s/%s", ErrNotFound, owner, name)
	}
	// --raw and --numstat read the same fixed trees independently, so run
	// them together and report errors in the order the calls are listed.
	var (
		rawOut, numstatOut []byte
		rawErr, numstatErr error
		wg                 sync.WaitGroup
	)
	wg.Go(func() {
		rawOut, rawErr = m.git(ctx, clonePath,
			DiffArgs("--raw", "-z", "-M", "-C",
				"--end-of-options", mergeBase, headSHA,
			)...,
		)
	})
	wg.Go(func() {
		numstatOut, numstatErr = m.git(ctx, clonePath,
			diffNumstatArgs(mergeBase, headSHA)...,
		)
	})
	wg.Wait()
	if rawErr != nil {
		return nil, fmt.Errorf("git diff --raw: %w", rawErr)
	}
	if numstatErr != nil {
		return nil, fmt.Errorf("git diff --numstat: %w", numstatErr)
	}
	files := ParseRawZ(rawOut)
	if files == nil {
		files = []DiffFile{}
	}
	counts := parseNumstatZ(numstatOut)
	// Ensure Hunks is never nil so JSON serializes as [] not null.
	for i := range files {
		if count, ok := counts[files[i].Path]; ok {
			files[i].Additions = count.additions
			files[i].Deletions = count.deletions
			files[i].IsBinary = count.binary
		}
		if files[i].Hunks == nil {
			files[i].Hunks = []Hunk{}
		}
	}
	m.markGenerated(ctx, clonePath, headSHA, files)
	SortDiffFiles(files)
	return files, nil
}

// DiffFile reads the status and old path that DiffFiles lists for path, and
// returns false when it lists none. Line counts may be missing.
func (m *Manager) DiffFile(
	ctx context.Context,
	platform, host, owner, name, mergeBase, headSHA, path string,
) (DiffFile, bool, error) {
	clonePath, err := m.clonePathForContext(ctx, platform, host, owner, name)
	if err != nil {
		return DiffFile{}, false, err
	}
	// An ordinary edit is quick to confirm from the one path.
	out, err := m.git(ctx, clonePath, DiffArgs("--raw", "-z", "--no-renames",
		"--end-of-options", mergeBase, headSHA, "--", ":(literal)"+path)...)
	if err == nil {
		files := ParseRawZ(out)
		if len(files) == 1 && files[0].Path == path && files[0].Status == "modified" {
			return files[0], true, nil
		}
	}
	// Any other path can be one side of a rename or copy, which Git finds only
	// by comparing all changed files. Errors are reported from there too.
	files, err := m.DiffFiles(ctx, platform, host, owner, name, mergeBase, headSHA)
	if err != nil {
		return DiffFile{}, false, err
	}
	i := slices.IndexFunc(files, func(file DiffFile) bool { return file.Path == path })
	if i < 0 {
		return DiffFile{}, false, nil
	}
	return files[i], true, nil
}

// SortDiffFiles orders files the same way Git path lists and the Pierre file
// tree displays them: folders before files at each level, then bytewise path
// segment order, with old_path as a stable tie-breaker.
func SortDiffFiles(files []DiffFile) {
	slices.SortFunc(files, func(a, b DiffFile) int {
		if cmp := compareDiffFilePaths(a.Path, b.Path); cmp != 0 {
			return cmp
		}
		return compareDiffFilePaths(a.OldPath, b.OldPath)
	})
}

func compareDiffFilePaths(left string, right string) int {
	leftParts := strings.Split(left, "/")
	rightParts := strings.Split(right, "/")
	partCount := min(len(leftParts), len(rightParts))
	for i := range partCount {
		if leftParts[i] == rightParts[i] {
			continue
		}
		leftIsDir := len(leftParts) > i+1
		rightIsDir := len(rightParts) > i+1
		if leftIsDir && !rightIsDir {
			return -1
		}
		if !leftIsDir && rightIsDir {
			return 1
		}
		return strings.Compare(leftParts[i], rightParts[i])
	}
	return len(leftParts) - len(rightParts)
}

type numstatCount struct {
	additions int
	deletions int
	binary    bool
}

func parseNumstatZ(data []byte) map[string]numstatCount {
	records := bytes.Split(data, []byte{0})
	counts := make(map[string]numstatCount)
	for i := 0; i < len(records); {
		record := string(records[i])
		if record == "" {
			i++
			continue
		}
		fields := strings.SplitN(record, "\t", 3)
		if len(fields) < 3 {
			i++
			continue
		}
		path := fields[2]
		if path == "" && i+2 < len(records) {
			path = string(records[i+2])
			i += 3
		} else {
			i++
		}
		if path == "" {
			continue
		}
		counts[path] = numstatCount{
			additions: parseNumstatInt(fields[0]),
			deletions: parseNumstatInt(fields[1]),
			binary:    fields[0] == "-",
		}
	}
	return counts
}

func parseNumstatInt(value string) int {
	if value == "-" {
		return 0
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return n
}

// Diff runs a two-dot git diff between mergeBase and headSHA and returns
// structured diff data. If hideWhitespace is true, passes -w to git diff.
func (m *Manager) Diff(
	ctx context.Context,
	platform, host, owner, name, mergeBase, headSHA string,
	hideWhitespace bool,
) (*DiffResult, error) {
	clonePath, err := m.clonePathForContext(ctx, platform, host, owner, name)
	if err != nil {
		return nil, err
	}

	// The whitespace-only set, the --raw file list, the patch, and the
	// numstat all read the same fixed trees and never each other's output, so
	// run them together. Errors are reported in the order the steps are listed.
	var (
		wsFiles                             map[string]bool
		rawOut, patchOut, numstatOut        []byte
		wsErr, rawErr, patchErr, numstatErr error
		wg                                  sync.WaitGroup
	)
	// Step 1: Whitespace-only files (also gives the count).
	wg.Go(func() {
		wsFiles, wsErr = m.whitespaceOnlyFiles(ctx, clonePath, mergeBase, headSHA)
	})
	// Step 2: Get file metadata from --raw -z (with rename/copy detection).
	wg.Go(func() {
		rawOut, rawErr = m.git(ctx, clonePath, diffRawArgs(mergeBase, headSHA, hideWhitespace)...)
	})
	// Step 3: Get patch content.
	wg.Go(func() {
		patchArgs := DiffArgs(
			"-M", "-C",
			"-U3",
		)
		patchArgs = AddDiffWhitespaceFlag(patchArgs, hideWhitespace)
		patchArgs = append(patchArgs, "--end-of-options", mergeBase, headSHA)
		patchOut, patchErr = m.git(ctx, clonePath, patchArgs...)
	})
	// Step 4: Get the binary flags DiffFiles reports. The patch has no binary
	// marker for a pure rename or mode change, and go-diff drops the marker
	// when the mode changes too.
	wg.Go(func() {
		numstatOut, numstatErr = m.git(ctx, clonePath, diffNumstatArgs(mergeBase, headSHA)...)
	})
	wg.Wait()
	if wsErr != nil {
		return nil, fmt.Errorf("whitespace count: %w", wsErr)
	}
	if rawErr != nil {
		return nil, fmt.Errorf("git diff --raw: %w", rawErr)
	}
	if patchErr != nil {
		return nil, fmt.Errorf("git diff patch: %w", patchErr)
	}
	if numstatErr != nil {
		return nil, fmt.Errorf("git diff --numstat: %w", numstatErr)
	}
	wsCount := len(wsFiles)

	files := ParsePatch(patchOut, ParseRawZ(rawOut))
	if files == nil {
		files = []DiffFile{}
	}
	counts := parseNumstatZ(numstatOut)
	for i := range files {
		files[i].IsBinary = counts[files[i].Path].binary
	}

	// Step 5: Tag or drop whitespace-only modifications.
	// In default mode they stay in the list and get tagged so the UI can
	// surface them; in hide mode they leave the list entirely. Both modes
	// need this server-side filter because git before 2.50 doesn't honor
	// -w in --raw output, so step 2 returns whitespace-only files even
	// when the caller asked to hide them.
	if hideWhitespace {
		filtered := files[:0]
		for i := range files {
			if files[i].Status == "modified" && wsFiles[files[i].Path] {
				continue
			}
			filtered = append(filtered, files[i])
		}
		files = filtered
	} else {
		for i := range files {
			if wsFiles[files[i].Path] {
				files[i].IsWhitespaceOnly = true
			}
		}
	}
	m.markGenerated(ctx, clonePath, headSHA, files)
	SortDiffFiles(files)

	return &DiffResult{
		WhitespaceOnlyCount: wsCount,
		Files:               files,
	}, nil
}

func (m *Manager) markGenerated(
	ctx context.Context,
	clonePath string,
	attrSource string,
	files []DiffFile,
) {
	if len(files) == 0 {
		return
	}
	generated := map[string]bool{}
	input := GeneratedAttributeInput(files)
	if len(input) > 0 {
		args := []string{"check-attr", "-z", "--stdin"}
		if attrSource != "" {
			args = append(args, "--source", attrSource)
		}
		args = append(args, "linguist-generated")
		if out, err := m.gitWithInput(ctx, clonePath, input, args...); err == nil {
			generated = ParseLinguistGeneratedAttributes(out)
		}
	}
	MarkGeneratedFiles(files, generated)
}

func (m *Manager) whitespaceOnlyFiles(
	ctx context.Context, clonePath, mergeBase, headSHA string,
) (map[string]bool, error) {
	// Compare --raw (full file list) against --numstat -w (files with
	// non-whitespace changes). --raw -w would be more symmetric, but git
	// before 2.50 ignores -w in --raw mode (it compares blob SHAs), so the
	// two outputs match and we conclude no file is whitespace-only — wrong
	// on every Ubuntu image that ships an older git, including the
	// Playwright noble image used by the e2e job (git 2.43). --numstat
	// honors -w in every supported git version, so we pivot through it.
	var (
		rawOut, numstatOut []byte
		rawErr, numstatErr error
		wg                 sync.WaitGroup
	)
	wg.Go(func() {
		rawOut, rawErr = m.git(ctx, clonePath, diffRawNoRenameArgs(mergeBase, headSHA, false)...)
	})
	wg.Go(func() {
		numstatOut, numstatErr = m.git(ctx, clonePath,
			DiffArgs("--numstat", "-z", "--no-renames", "-w",
				"--end-of-options", mergeBase, headSHA,
			)...,
		)
	})
	wg.Wait()
	if rawErr != nil {
		return nil, rawErr
	}
	if numstatErr != nil {
		return nil, numstatErr
	}

	allFiles := parseRawZPaths(rawOut)
	nonWhitespace := parseNumstatZ(numstatOut)

	result := make(map[string]bool)
	for f := range allFiles {
		if _, ok := nonWhitespace[f]; !ok {
			result[f] = true
		}
	}
	return result, nil
}

func diffRawArgs(mergeBase, headSHA string, hideWhitespace bool) []string {
	args := AddDiffWhitespaceFlag(DiffArgs(
		"--raw", "--no-abbrev", "-z", "-M", "-C",
	), hideWhitespace)
	return append(args, "--end-of-options", mergeBase, headSHA)
}

func diffNumstatArgs(mergeBase, headSHA string) []string {
	return DiffArgs("--numstat", "-z", "-M", "-C", "--end-of-options", mergeBase, headSHA)
}

func diffRawNoRenameArgs(mergeBase, headSHA string, hideWhitespace bool) []string {
	args := AddDiffWhitespaceFlag(
		DiffArgs("--raw", "-z", "--no-renames"), hideWhitespace,
	)
	return append(args, "--end-of-options", mergeBase, headSHA)
}

// DiffArgs builds a git diff argument list with external diff drivers and
// textconv filters disabled, so repo-local config can never execute commands
// during diff generation. It also fixes the color, path prefixes, path quoting
// and submodule format ParsePatch expects, which Git config can change;
// --default-prefix needs Git 2.41.
// All diff invocations, including the worktree diffs in internal/workspace,
// must build their arguments through this helper.
func DiffArgs(args ...string) []string {
	result := make([]string, 0, len(args)+9)
	result = append(result, "-c", "core.quotePath=true", "diff", "--no-ext-diff", "--no-textconv",
		"--no-color", "--src-prefix=a/", "--dst-prefix=b/", "--submodule=short")
	return append(result, args...)
}

// AddDiffWhitespaceFlag appends -w to a DiffArgs-built flag list. Call it
// before positional revision or pathspec arguments are appended.
func AddDiffWhitespaceFlag(args []string, hideWhitespace bool) []string {
	if !hideWhitespace {
		return args
	}
	withWhitespace := make([]string, 0, len(args)+1)
	withWhitespace = append(withWhitespace, args...)
	return append(withWhitespace, "-w")
}

// FileContent returns one file's blob content at ref. maxBytes guards API
// callers from accidentally loading very large assets into memory.
func (m *Manager) FileContent(
	ctx context.Context,
	platform, host, owner, name, ref, filePath string,
	maxBytes int64,
) (*FileContent, error) {
	clonePath, err := m.clonePathForContext(ctx, platform, host, owner, name)
	if err != nil {
		return nil, err
	}
	object := ref + ":" + filePath
	sizeOut, err := m.git(ctx, clonePath, "cat-file", "-s", object)
	if err != nil {
		return nil, fmt.Errorf("git cat-file -s: %w", err)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("parse blob size: %w", err)
	}
	if maxBytes > 0 && size > maxBytes {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, size)
	}
	data, err := m.git(ctx, clonePath, "cat-file", "blob", object)
	if err != nil {
		return nil, fmt.Errorf("git cat-file blob: %w", err)
	}
	return &FileContent{
		Path: filePath,
		Data: data,
		Size: size,
	}, nil
}

// parseRawZPaths extracts just the file paths from --raw -z output.
func parseRawZPaths(data []byte) map[string]bool {
	files := ParseRawZ(data)
	paths := make(map[string]bool, len(files))
	for _, f := range files {
		paths[f.Path] = true
	}
	return paths
}
