package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/procutil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"
)

type WorktreeDiffBase string

const (
	WorktreeDiffBaseHead        WorktreeDiffBase = "head"
	WorktreeDiffBasePushed      WorktreeDiffBase = "pushed"
	WorktreeDiffBaseMergeTarget WorktreeDiffBase = "merge-target"
)

const maxUntrackedTextFileBytes = 1 << 20

// gitBinaryCheckBytes is how far into a file Git looks for a NUL byte when it
// decides whether the file is binary.
const gitBinaryCheckBytes = 8000

var workspaceDiffTracer = otel.Tracer("go.kenn.io/forge/internal/workspace/diff")

var untrackedFileReads = newUntrackedReadPool(runtime.GOMAXPROCS(0))

type untrackedReadPool struct {
	limit int
	sem   *semaphore.Weighted
}

func newUntrackedReadPool(limit int) *untrackedReadPool {
	limit = max(limit, 1)
	return &untrackedReadPool{
		limit: limit,
		sem:   semaphore.NewWeighted(int64(limit)),
	}
}

func WorktreeDiffFiles(
	ctx context.Context,
	dir string,
	base WorktreeDiffBase,
	hideWhitespace bool,
) ([]gitclone.DiffFile, bool, error) {
	baseRef, ok, err := worktreeDiffBaseRef(ctx, dir, base)
	if err != nil || !ok {
		return nil, ok, err
	}

	return worktreeDiffFilesFromRef(ctx, dir, baseRef, hideWhitespace)
}

func WorktreeDiffWhitespaceOnlyCountBetween(
	ctx context.Context,
	dir string,
	fromRef string,
	toRef string,
) (int, bool, error) {
	count, err := worktreeWhitespaceOnlyCount(ctx, dir, fromRef, toRef, "")
	return count, err == nil, err
}

func worktreeDiffFilesFromRef(
	ctx context.Context,
	dir string,
	baseRef string,
	hideWhitespace bool,
) ([]gitclone.DiffFile, bool, error) {
	files, err := worktreeDiffFilesFromRefs(
		ctx, dir, baseRef, "", hideWhitespace, true,
	)
	return files, err == nil, err
}

func worktreeDiffFilesFromRefs(
	ctx context.Context,
	dir string,
	baseRef string,
	headRef string,
	hideWhitespace bool,
	includeUntracked bool,
) ([]gitclone.DiffFile, error) {
	rawArgs := appendWorktreeHeadRef(gitclone.AddDiffWhitespaceFlag(gitclone.DiffArgs(
		"--raw", "-z", "-M", "-C", baseRef,
	), hideWhitespace), headRef)
	rawOut, err := worktreeDiffGitPhase(ctx, "workspace.diff.git.raw", dir, rawArgs...)
	if err != nil {
		return nil, fmt.Errorf("git diff --raw: %w", err)
	}
	files := gitclone.ParseRawZ(rawOut)
	if files == nil {
		files = []gitclone.DiffFile{}
	}

	numstatArgs := appendWorktreeHeadRef(gitclone.AddDiffWhitespaceFlag(gitclone.DiffArgs(
		"--numstat", "-z", "-M", "-C", baseRef,
	), hideWhitespace), headRef)
	numstatOut, err := worktreeDiffGitPhase(
		ctx, "workspace.diff.git.numstat", dir, numstatArgs...,
	)
	if err != nil {
		return nil, fmt.Errorf("git diff --numstat: %w", err)
	}
	counts := parseWorktreeNumstatZ(numstatOut)
	applyWorktreeNumstat(files, counts)
	whitespaceFiles, err := worktreeWhitespaceOnlyFilesAggregate(
		ctx, dir, baseRef, headRef, "",
	)
	if err != nil {
		return nil, fmt.Errorf("whitespace files: %w", err)
	}
	for i := range files {
		files[i].IsWhitespaceOnly = whitespaceFiles[files[i].Path]
	}
	if hideWhitespace {
		filtered := files[:0]
		for i := range files {
			if files[i].Status == "modified" && whitespaceFiles[files[i].Path] {
				continue
			}
			filtered = append(filtered, files[i])
		}
		files = filtered
	}
	if includeUntracked {
		untracked, untrackedErr := worktreeUntrackedFiles(ctx, dir, false, hideWhitespace)
		if untrackedErr != nil {
			return nil, fmt.Errorf("untracked files: %w", untrackedErr)
		}
		files = append(files, untracked...)
	}
	attributeSource := ""
	if !includeUntracked {
		attributeSource = headRef
	}
	markWorktreeGeneratedFiles(ctx, dir, attributeSource, files)
	gitclone.SortDiffFiles(files)
	return files, nil
}

func WorktreeDiff(
	ctx context.Context,
	dir string,
	base WorktreeDiffBase,
	hideWhitespace bool,
) (*gitclone.DiffResult, bool, error) {
	baseRef, ok, err := worktreeDiffBaseRef(ctx, dir, base)
	if err != nil || !ok {
		return nil, ok, err
	}

	return worktreeDiffFromRef(ctx, dir, baseRef, hideWhitespace)
}

func WorktreeFileDiff(
	ctx context.Context,
	dir string,
	base WorktreeDiffBase,
	hideWhitespace bool,
	path string,
) (*gitclone.DiffResult, bool, error) {
	baseRef, ok, err := worktreeDiffBaseRef(ctx, dir, base)
	if err != nil || !ok {
		return nil, ok, err
	}

	return worktreeDiffFromRefPath(ctx, dir, baseRef, hideWhitespace, path)
}

func WorktreeDiffAgainstMergeTarget(
	ctx context.Context,
	dir string,
	targetBranch string,
	hideWhitespace bool,
) (*gitclone.DiffResult, bool, error) {
	baseRef, ok, err := worktreeMergeTargetBaseRef(ctx, dir, targetBranch)
	if err != nil || !ok {
		return nil, ok, err
	}

	return worktreeDiffFromRef(ctx, dir, baseRef, hideWhitespace)
}

func worktreeDiffFromRef(
	ctx context.Context,
	dir string,
	baseRef string,
	hideWhitespace bool,
) (*gitclone.DiffResult, bool, error) {
	return worktreeDiffFromRefPath(ctx, dir, baseRef, hideWhitespace, "")
}

func worktreeDiffFromRefPath(
	ctx context.Context,
	dir string,
	baseRef string,
	hideWhitespace bool,
	path string,
) (*gitclone.DiffResult, bool, error) {
	result, err := worktreeDiffFromRefsPath(
		ctx, dir, baseRef, "", hideWhitespace, path, true,
	)
	return result, err == nil, err
}

func worktreeDiffFromRefsPath(
	ctx context.Context,
	dir string,
	baseRef string,
	headRef string,
	hideWhitespace bool,
	path string,
	includeUntracked bool,
) (*gitclone.DiffResult, error) {
	path, err := cleanWorktreeDiffPath(path)
	if err != nil {
		return nil, err
	}

	rawArgs := appendWorktreeHeadRef(gitclone.AddDiffWhitespaceFlag(gitclone.DiffArgs(
		"--raw", "-z", "-M", "-C",
		baseRef,
	), hideWhitespace), headRef)
	rawArgs = appendWorktreePathspec(rawArgs, path)
	rawOut, err := worktreeDiffGitPhase(ctx, "workspace.diff.git.raw", dir, rawArgs...)
	if err != nil {
		return nil, fmt.Errorf("git diff --raw: %w", err)
	}
	files := gitclone.ParseRawZ(rawOut)

	numstatArgs := appendWorktreeHeadRef(gitclone.AddDiffWhitespaceFlag(gitclone.DiffArgs(
		"--numstat", "-z", "-M", "-C",
		baseRef,
	), hideWhitespace), headRef)
	numstatArgs = appendWorktreePathspec(numstatArgs, path)
	numstatOut, err := worktreeDiffGitPhase(ctx, "workspace.diff.git.numstat", dir, numstatArgs...)
	if err != nil {
		return nil, fmt.Errorf("git diff --numstat: %w", err)
	}

	patchArgs := appendWorktreeHeadRef(gitclone.AddDiffWhitespaceFlag(gitclone.DiffArgs(
		"-M", "-C", "-U3", baseRef,
	), hideWhitespace), headRef)
	patchArgs = appendWorktreePathspec(patchArgs, path)
	patchOut, err := worktreeDiffGitPhase(ctx, "workspace.diff.git.patch", dir, patchArgs...)
	if err != nil {
		return nil, fmt.Errorf("git diff patch: %w", err)
	}
	assembleCtx, assembleSpan := workspaceDiffTracer.Start(ctx, "workspace.diff.assemble")
	defer assembleSpan.End()
	files = gitclone.ParsePatch(patchOut, files)
	if files == nil {
		files = []gitclone.DiffFile{}
	}
	counts := parseWorktreeNumstatZ(numstatOut)
	applyWorktreeNumstat(files, counts)
	if hideWhitespace {
		files = dropWhitespaceOnlyModifications(files, counts)
	}

	var wsCount int
	whitespaceCtx, whitespaceSpan := workspaceDiffTracer.Start(
		assembleCtx, "workspace.diff.whitespace",
	)
	if hideWhitespace {
		wsCount, err = worktreeWhitespaceOnlyCountFromPatch(
			whitespaceCtx, dir, baseRef, headRef, path,
		)
		if err != nil {
			whitespaceSpan.RecordError(err)
			whitespaceSpan.End()
			return nil, fmt.Errorf("whitespace count: %w", err)
		}
	} else {
		wsCount, err = classifyWorkspaceWhitespaceOnly(
			whitespaceCtx,
			dir,
			baseRef,
			headRef,
			includeUntracked,
			files,
			worktreeRawModeChanges(rawOut),
		)
		if err != nil {
			whitespaceSpan.RecordError(err)
			whitespaceSpan.End()
			return nil, fmt.Errorf("classify whitespace-only files: %w", err)
		}
	}
	whitespaceSpan.SetAttributes(attribute.Int("workspace.diff.whitespace_only_files", wsCount))
	whitespaceSpan.End()
	untrackedCtx, untrackedSpan := workspaceDiffTracer.Start(
		assembleCtx, "workspace.diff.untracked",
	)
	if includeUntracked && path == "" {
		untracked, untrackedErr := worktreeUntrackedFiles(
			untrackedCtx, dir, true, hideWhitespace,
		)
		if untrackedErr != nil {
			untrackedSpan.RecordError(untrackedErr)
			untrackedSpan.End()
			return nil, fmt.Errorf("untracked files: %w", untrackedErr)
		}
		files = append(files, untracked...)
	} else if includeUntracked {
		file, ok, untrackedErr := worktreeUntrackedFile(
			untrackedCtx, dir, path, true, hideWhitespace,
		)
		if untrackedErr != nil {
			untrackedSpan.RecordError(untrackedErr)
			untrackedSpan.End()
			return nil, fmt.Errorf("untracked file: %w", untrackedErr)
		}
		if ok {
			files = append(files, file)
		}
	}
	untrackedSpan.End()
	generatedCtx, generatedSpan := workspaceDiffTracer.Start(
		assembleCtx, "workspace.diff.generated_attributes",
	)
	attributeSource := ""
	if !includeUntracked {
		attributeSource = headRef
	}
	markWorktreeGeneratedFiles(generatedCtx, dir, attributeSource, files)
	generatedSpan.End()
	gitclone.SortDiffFiles(files)
	assembleSpan.SetAttributes(attribute.Int("workspace.diff.file_count", len(files)))

	return &gitclone.DiffResult{
		WhitespaceOnlyCount: wsCount,
		Files:               files,
	}, nil
}

func worktreeBlobContent(
	ctx context.Context,
	dir string,
	ref string,
	path string,
	maxBytes int64,
) (*gitclone.FileContent, error) {
	object := ref + ":" + path
	sizeOut, err := worktreeGitOutput(ctx, dir, "cat-file", "-s", object)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", gitclone.ErrNotFound, err)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("parse blob size: %w", err)
	}
	if maxBytes > 0 && size > maxBytes {
		return nil, fmt.Errorf("%w: %d bytes", gitclone.ErrTooLarge, size)
	}
	data, err := worktreeGitOutput(ctx, dir, "cat-file", "blob", object)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", gitclone.ErrNotFound, err)
	}
	return &gitclone.FileContent{Path: path, Data: data, Size: size}, nil
}

func readWorktreeFileContent(
	dir string,
	path string,
	maxBytes int64,
) (*gitclone.FileContent, error) {
	opened, err := openWorktreePath(dir, path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", gitclone.ErrNotFound, err)
	}
	if opened.file == nil {
		data := []byte(opened.symlinkTarget)
		if maxBytes > 0 && int64(len(data)) > maxBytes {
			return nil, fmt.Errorf("%w: %d bytes", gitclone.ErrTooLarge, len(data))
		}
		return &gitclone.FileContent{Path: path, Data: data, Size: int64(len(data))}, nil
	}
	defer opened.file.Close()
	if maxBytes > 0 && opened.info.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %d bytes", gitclone.ErrTooLarge, opened.info.Size())
	}
	limit := opened.info.Size()
	if maxBytes > 0 {
		limit = maxBytes + 1
	}
	data, err := io.ReadAll(io.LimitReader(opened.file, limit))
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%w: %d bytes", gitclone.ErrTooLarge, len(data))
	}
	return &gitclone.FileContent{Path: path, Data: data, Size: opened.info.Size()}, nil
}

func markWorktreeGeneratedFiles(
	ctx context.Context,
	dir string,
	attributeSource string,
	files []gitclone.DiffFile,
) {
	if len(files) == 0 {
		return
	}
	generated := map[string]bool{}
	input := gitclone.GeneratedAttributeInput(files)
	if len(input) > 0 {
		args := []string{"check-attr", "-z", "--stdin"}
		if attributeSource != "" {
			args = append(args, "--source", attributeSource)
		}
		args = append(args, "linguist-generated")
		out, err := worktreeGitOutputWithInput(ctx, dir, input, args...)
		if err == nil {
			generated = gitclone.ParseLinguistGeneratedAttributes(out)
		}
	}
	gitclone.MarkGeneratedFiles(files, generated)
}

func applyWorktreeNumstat(
	files []gitclone.DiffFile,
	counts map[string]worktreeNumstatCount,
) {
	for i := range files {
		if count, ok := counts[files[i].Path]; ok {
			files[i].Additions = count.additions
			files[i].Deletions = count.deletions
		}
		if files[i].Hunks == nil {
			files[i].Hunks = []gitclone.Hunk{}
		}
	}
}

// dropWhitespaceOnlyModifications removes "modified" entries that --raw lists
// but --numstat omits under -w. git's --raw output ignores -w (it compares
// blob SHAs), while --numstat honors it, so absence from the numstat map
// reliably indicates a whitespace-only modification. Renames, copies, adds,
// and deletes are preserved since their inclusion in --raw still represents
// a real history change even with 0/0 counts.
func dropWhitespaceOnlyModifications(
	files []gitclone.DiffFile,
	counts map[string]worktreeNumstatCount,
) []gitclone.DiffFile {
	out := files[:0]
	for i := range files {
		if files[i].Status == "modified" {
			if _, ok := counts[files[i].Path]; !ok {
				continue
			}
		}
		out = append(out, files[i])
	}
	return out
}

func appendWorktreePathspec(args []string, path string) []string {
	if path == "" {
		return args
	}
	return append(args, "--", path)
}

func appendWorktreeHeadRef(args []string, headRef string) []string {
	if headRef == "" {
		return args
	}
	return append(args, headRef)
}

func cleanWorktreeDiffPath(path string) (string, error) {
	if path == "" {
		return "", nil
	}
	if strings.Contains(path, "\x00") {
		return "", errors.New("diff path contains NUL byte")
	}
	path = filepath.ToSlash(path)
	if strings.HasPrefix(path, "/") {
		return "", errors.New("diff path must be relative")
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	if clean == "." ||
		clean == ".." ||
		strings.HasPrefix(clean, "../") {
		return "", errors.New("diff path must stay inside worktree")
	}
	return clean, nil
}

func worktreeUntrackedFiles(
	ctx context.Context,
	dir string,
	withHunks bool,
	hideWhitespace bool,
) ([]gitclone.DiffFile, error) {
	out, err := worktreeGitOutput(
		ctx, dir, "ls-files", "--others", "--exclude-standard", "-z",
	)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, nil
	}
	parts := bytes.Split(out, []byte{0})
	paths := make([]string, 0, len(parts))
	for _, part := range parts {
		path := string(part)
		if path == "" {
			continue
		}
		paths = append(paths, path)
	}
	return worktreeUntrackedFilesFromPaths(
		ctx, dir, paths, withHunks, hideWhitespace,
	)
}

func worktreeUntrackedFile(
	ctx context.Context,
	dir string,
	path string,
	withHunks bool,
	hideWhitespace bool,
) (gitclone.DiffFile, bool, error) {
	out, err := worktreeGitOutput(
		ctx, dir, "ls-files", "--others", "--exclude-standard", "-z",
		"--", path,
	)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return gitclone.DiffFile{}, false, ctxErr
		}
		return gitclone.DiffFile{}, false, nil
	}
	for part := range bytes.SplitSeq(out, []byte{0}) {
		if string(part) != path {
			continue
		}
		files, filesErr := worktreeUntrackedFilesFromPaths(
			ctx, dir, []string{path}, withHunks, hideWhitespace,
		)
		if filesErr != nil {
			return gitclone.DiffFile{}, false, filesErr
		}
		if len(files) == 0 {
			return gitclone.DiffFile{}, false, nil
		}
		return files[0], true, nil
	}
	return gitclone.DiffFile{}, false, nil
}

func worktreeUntrackedFilesFromPaths(
	ctx context.Context,
	dir string,
	paths []string,
	withHunks bool,
	hideWhitespace bool,
) ([]gitclone.DiffFile, error) {
	type result struct {
		file gitclone.DiffFile
		ok   bool
	}
	attributes, err := diffAttributes(ctx, dir, paths)
	if err != nil {
		return nil, fmt.Errorf("diff attributes: %w", err)
	}
	results := make([]result, len(paths))
	err = untrackedFileReads.run(ctx, paths, func(
		readCtx context.Context, index int, path string,
	) error {
		file, ok, readErr := buildUntrackedDiffFile(
			readCtx, dir, path, attributes[path], withHunks, hideWhitespace,
		)
		if readErr != nil {
			return readErr
		}
		results[index] = result{file: file, ok: ok}
		return nil
	})
	if err != nil {
		return nil, err
	}

	files := make([]gitclone.DiffFile, 0, len(results))
	for _, result := range results {
		if result.ok {
			files = append(files, result.file)
		}
	}
	return files, nil
}

// diffAttributes returns each path's "diff" attribute as git check-attr prints it.
func diffAttributes(ctx context.Context, dir string, paths []string) (map[string]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	input := []byte(strings.Join(paths, "\x00") + "\x00")
	out, err := worktreeGitOutputWithInput(
		ctx, dir, input, "-c", "core.fsmonitor=false", "check-attr", "-z", "--stdin", "diff",
	)
	if err != nil {
		return nil, err
	}
	// Each record is a path, the attribute name and its value.
	fields := strings.Split(string(out), "\x00")
	attributes := make(map[string]string, len(paths))
	for i := 0; i+2 < len(fields); i += 3 {
		attributes[fields[i]] = fields[i+2]
	}
	return attributes, nil
}

func (p *untrackedReadPool) run(
	ctx context.Context,
	paths []string,
	read func(context.Context, int, string) error,
) error {
	type job struct {
		index int
		path  string
	}
	group, groupCtx := errgroup.WithContext(ctx)
	jobs := make(chan job)
	workerCount := min(p.limit, len(paths))
	for range workerCount {
		group.Go(func() error {
			for {
				select {
				case <-groupCtx.Done():
					return groupCtx.Err()
				case item, ok := <-jobs:
					if !ok {
						return nil
					}
					if err := p.sem.Acquire(groupCtx, 1); err != nil {
						return err
					}
					readErr := read(groupCtx, item.index, item.path)
					p.sem.Release(1)
					if readErr != nil {
						return readErr
					}
				}
			}
		})
	}

	for index, path := range paths {
		select {
		case jobs <- job{index: index, path: path}:
		case <-groupCtx.Done():
			close(jobs)
			if err := group.Wait(); err != nil {
				return err
			}
			return ctx.Err()
		}
	}
	close(jobs)
	if err := group.Wait(); err != nil {
		return err
	}
	return ctx.Err()
}

func buildUntrackedDiffFile(
	ctx context.Context,
	dir string,
	path string,
	diffAttribute string,
	withHunks bool,
	hideWhitespace bool,
) (gitclone.DiffFile, bool, error) {
	if path == "" {
		return gitclone.DiffFile{}, false, nil
	}
	file := gitclone.DiffFile{
		Path:    filepath.ToSlash(path),
		OldPath: filepath.ToSlash(path),
		Status:  "added",
		Hunks:   []gitclone.Hunk{},
	}
	content, symlink, ok, err := readUntrackedFileContent(ctx, dir, path)
	if errors.Is(err, gitclone.ErrTooLarge) {
		file.IsBinary = true
		return file, true, nil
	}
	if err != nil || !ok {
		return gitclone.DiffFile{}, false, err
	}
	binary := bytes.IndexByte(content[:min(len(content), gitBinaryCheckBytes)], 0) >= 0
	switch {
	case symlink:
		file.Raw.NewMode = "120000"
	case diffAttribute == "set":
		binary = false
	case diffAttribute == "unset":
		binary = len(content) > 0
	}
	if hideWhitespace && len(content) > 0 && !binary &&
		!bytes.Contains(content, []byte{0}) &&
		len(bytes.TrimSpace(content)) == 0 {
		return gitclone.DiffFile{}, false, nil
	}
	if binary {
		file.IsBinary = true
		return file, true, nil
	}
	file.Additions = countAddedLines(content)
	if withHunks && len(content) > 0 {
		file.Hunks = []gitclone.Hunk{
			untrackedFileHunk(content),
		}
		file.Patch = gitclone.BuildPatch(file)
	}
	return file, true, nil
}

func readUntrackedFileContent(
	ctx context.Context,
	root string,
	relative string,
) (content []byte, symlink, ok bool, err error) {
	if err := ctx.Err(); err != nil {
		return nil, false, false, err
	}
	clean, err := cleanWorktreeDiffPath(relative)
	if err != nil {
		return nil, false, false, err
	}
	opened, err := openWorktreePath(root, clean)
	if err != nil {
		if err := ctx.Err(); err != nil {
			return nil, false, false, err
		}
		return nil, false, false, nil
	}
	if opened.file == nil {
		return []byte(opened.symlinkTarget), true, true, nil
	}
	defer opened.file.Close()
	if opened.info.Size() > maxUntrackedTextFileBytes {
		return nil, false, false, gitclone.ErrTooLarge
	}
	content, err = readAllWithContext(ctx, opened.file, maxUntrackedTextFileBytes+1)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, false, ctxErr
		}
		return nil, false, false, nil
	}
	if len(content) > maxUntrackedTextFileBytes {
		return nil, false, false, gitclone.ErrTooLarge
	}
	return content, false, true, nil
}

func readAllWithContext(ctx context.Context, reader io.Reader, limit int64) ([]byte, error) {
	limited := io.LimitReader(reader, limit)
	buffer := bytes.NewBuffer(nil)
	chunk := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		read, err := limited.Read(chunk)
		if read > 0 {
			_, _ = buffer.Write(chunk[:read])
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, io.EOF) {
			return buffer.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func countAddedLines(content []byte) int {
	if len(content) == 0 {
		return 0
	}
	count := bytes.Count(content, []byte{'\n'})
	if content[len(content)-1] != '\n' {
		count++
	}
	return count
}

func untrackedFileHunk(content []byte) gitclone.Hunk {
	text := string(content)
	rawLines := strings.Split(text, "\n")
	lines := make([]gitclone.Line, 0, len(rawLines))
	for i, line := range rawLines {
		if i == len(rawLines)-1 && line == "" {
			continue
		}
		lines = append(lines, gitclone.Line{
			Type:      "add",
			Content:   line,
			NewNum:    len(lines) + 1,
			NoNewline: i == len(rawLines)-1 && !strings.HasSuffix(text, "\n"),
		})
	}
	return gitclone.Hunk{
		OldStart: 0,
		OldCount: 0,
		NewStart: 1,
		NewCount: len(lines),
		Lines:    lines,
	}
}

type worktreeNumstatCount struct {
	additions int
	deletions int
}

func parseWorktreeNumstatZ(data []byte) map[string]worktreeNumstatCount {
	records := bytes.Split(data, []byte{0})
	counts := make(map[string]worktreeNumstatCount)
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
		counts[path] = worktreeNumstatCount{
			additions: parseWorktreeNumstatInt(fields[0]),
			deletions: parseWorktreeNumstatInt(fields[1]),
		}
	}
	return counts
}

func parseWorktreeNumstatInt(value string) int {
	if value == "-" {
		return 0
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		return 0
	}
	return n
}

func worktreeWhitespaceOnlyCount(
	ctx context.Context, dir string, baseRef string, headRef string, path string,
) (int, error) {
	files, err := worktreeWhitespaceOnlyFilesAggregate(ctx, dir, baseRef, headRef, path)
	return len(files), err
}

func worktreeWhitespaceOnlyFilesAggregate(
	ctx context.Context, dir string, baseRef string, headRef string, path string,
) (map[string]bool, error) {
	rawArgs := appendWorktreePathspec(appendWorktreeHeadRef(gitclone.DiffArgs(
		"--raw", "-z", "--no-renames", baseRef,
	), headRef), path)
	rawOut, err := worktreeDiffGitPhase(ctx, "workspace.diff.git.raw", dir, rawArgs...)
	if err != nil {
		return nil, fmt.Errorf("git diff --raw: %w", err)
	}
	numstatArgs := appendWorktreePathspec(appendWorktreeHeadRef(gitclone.DiffArgs(
		"--numstat", "-z", "--no-renames", "-w", baseRef,
	), headRef), path)
	numstatOut, err := worktreeDiffGitPhase(
		ctx, "workspace.diff.git.numstat", dir, numstatArgs...,
	)
	if err != nil {
		return nil, fmt.Errorf("git diff --numstat -w: %w", err)
	}
	nonWhitespace := parseWorktreeNumstatZ(numstatOut)
	modeChanges := worktreeRawModeChanges(rawOut)
	result := make(map[string]bool)
	for _, file := range gitclone.ParseRawZ(rawOut) {
		if file.Status != "modified" || modeChanges[file.Path] {
			continue
		}
		if _, ok := nonWhitespace[file.Path]; !ok {
			result[file.Path] = true
		}
	}
	return result, nil
}

func worktreeWhitespaceOnlyCountFromPatch(
	ctx context.Context, dir string, baseRef string, headRef string, path string,
) (int, error) {
	rawArgs := appendWorktreePathspec(appendWorktreeHeadRef(gitclone.DiffArgs(
		"--raw", "-z", "-M", "-C", baseRef,
	), headRef), path)
	rawOut, err := worktreeDiffGitPhase(ctx, "workspace.diff.git.raw", dir, rawArgs...)
	if err != nil {
		return 0, fmt.Errorf("git diff --raw: %w", err)
	}
	patchArgs := appendWorktreePathspec(appendWorktreeHeadRef(gitclone.DiffArgs(
		"-M", "-C", "-U3", baseRef,
	), headRef), path)
	patchOut, err := worktreeDiffGitPhase(ctx, "workspace.diff.git.patch", dir, patchArgs...)
	if err != nil {
		return 0, fmt.Errorf("git diff patch: %w", err)
	}
	files := gitclone.ParsePatch(patchOut, gitclone.ParseRawZ(rawOut))
	if files == nil {
		files = []gitclone.DiffFile{}
	}
	return classifyWhitespaceOnly(files, worktreeRawModeChanges(rawOut)), nil
}

func worktreeRawModeChanges(data []byte) map[string]bool {
	parts := bytes.Split(data, []byte{0})
	changed := make(map[string]bool)
	for i := 0; i < len(parts); i++ {
		header := string(parts[i])
		if !strings.HasPrefix(header, ":") {
			continue
		}
		fields := strings.Fields(header)
		if len(fields) < 5 {
			continue
		}
		i++
		if i >= len(parts) {
			break
		}
		path := string(parts[i])
		status := fields[4]
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			i++
			if i >= len(parts) {
				break
			}
			path = string(parts[i])
		}
		if fields[0] != ":"+fields[1] && path != "" {
			changed[path] = true
		}
	}
	return changed
}

func worktreeDiffBaseRef(
	ctx context.Context,
	dir string,
	base WorktreeDiffBase,
) (string, bool, error) {
	switch base {
	case WorktreeDiffBaseHead:
		return "HEAD", true, nil
	case WorktreeDiffBasePushed:
		upstream, _, ok, err := worktreeUpstreamDivergence(ctx, dir)
		if err != nil || !ok {
			return "", ok, err
		}
		return upstream, true, nil
	default:
		return "", false, fmt.Errorf("unknown worktree diff base %q", base)
	}
}

func worktreeMergeTargetBaseRef(
	ctx context.Context,
	dir string,
	targetBranch string,
) (string, bool, error) {
	targetBranch = strings.TrimSpace(targetBranch)
	if targetBranch == "" {
		return "", false, nil
	}
	if _, refErr := worktreeGitOutput(
		ctx, dir, "check-ref-format", "--branch", targetBranch,
	); refErr == nil {
		targetRef := "refs/remotes/origin/" + targetBranch
		if _, verifyErr := worktreeGitOutput(
			ctx, dir, "rev-parse", "--verify", "--quiet",
			targetRef+"^{commit}",
		); verifyErr == nil {
			out, err := worktreeGitOutput(
				ctx, dir, "merge-base", targetRef, "HEAD",
			)
			if err != nil {
				return "", false, fmt.Errorf("git merge-base: %w", err)
			}
			baseRef := strings.TrimSpace(string(out))
			if baseRef == "" {
				return "", false, nil
			}
			return baseRef, true, nil
		}
	}
	return "", false, nil
}

// worktreeForkPointBaseRef returns the newest commit shared by the worktree and
// the commit checked out at projectPath. It is unavailable when that checkout
// has no commit or shares no history with the worktree.
func worktreeForkPointBaseRef(
	ctx context.Context,
	dir string,
	projectPath string,
) (string, bool, error) {
	projectHead, ok, err := gitRefSHA(ctx, projectPath, "HEAD")
	if err != nil {
		return "", false, fmt.Errorf("git rev-parse: %w", err)
	}
	if !ok {
		return "", false, nil
	}
	out, err := worktreeGitOutput(ctx, dir, "merge-base", projectHead, "HEAD")
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("git merge-base: %w", err)
	}
	return strings.TrimSpace(string(out)), true, nil
}

func worktreeGitOutput(
	ctx context.Context,
	dir string,
	args ...string,
) ([]byte, error) {
	return worktreeGitOutputWithInput(ctx, dir, nil, args...)
}

func worktreeDiffGitPhase(
	ctx context.Context,
	name string,
	dir string,
	args ...string,
) ([]byte, error) {
	phaseCtx, span := workspaceDiffTracer.Start(ctx, name)
	defer span.End()
	out, err := worktreeGitOutput(phaseCtx, dir, args...)
	span.SetAttributes(attribute.Int("workspace.diff.output_bytes", len(out)))
	if err != nil {
		span.RecordError(err)
	}
	return out, err
}

func worktreeGitOutputWithInput(
	ctx context.Context,
	dir string,
	input []byte,
	args ...string,
) ([]byte, error) {
	if dir == "" {
		return nil, errors.New("empty worktree dir")
	}
	// procutil.GitRunner provides kenn-forge's required git hygiene for workspace
	// reads: strip inherited GIT_* hook state, ignore user/system config,
	// and disable interactive prompts. The procutil wrapper below preserves
	// the app-wide git subprocess capacity guard for potentially expensive
	// diff commands.
	cmd := procutil.GitRunner().Command(ctx, dir, args...)
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := procutil.Output(ctx, cmd, "git workspace diff subprocess capacity")
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
