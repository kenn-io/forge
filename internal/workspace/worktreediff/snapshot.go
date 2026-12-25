package worktreediff

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/workspace/worktreegit"
	"go.opentelemetry.io/otel/attribute"
)

type SnapshotSpec struct {
	WorktreePath      string
	Base              Base
	MergeTargetBranch string
	ProjectPath       string
	FromSHA           string
	ToSHA             string
	HideWhitespace    bool
}

type ResolvedSnapshotSpec struct {
	SnapshotSpec
	BaseRef          string
	HeadRef          string
	BaseOID          string
	HeadOID          string
	IncludeUntracked bool
}

type Fingerprint string

const maxDiffContentDigestEntries = 4096

var diffContentDigests = struct {
	sync.Mutex
	entries map[string]diffContentDigestEntry
}{entries: make(map[string]diffContentDigestEntry)}

type diffContentDigestEntry struct {
	identity string
	digest   [sha256.Size]byte
	usedAt   time.Time
}

// ResolveSnapshotHeadOID resolves only the head ref needed to compare a cached snapshot.
func ResolveSnapshotHeadOID(
	ctx context.Context,
	spec SnapshotSpec,
) (string, error) {
	absPath, err := filepath.Abs(spec.WorktreePath)
	if err != nil {
		return "", err
	}
	headRef := spec.ToSHA
	if headRef == "" {
		headRef = "HEAD"
	}
	return resolveDiffOID(ctx, filepath.Clean(absPath), headRef, "commit")
}

func ResolveSnapshotSpec(
	ctx context.Context,
	spec SnapshotSpec,
) (ResolvedSnapshotSpec, bool, error) {
	ctx, span := workspaceDiffTracer.Start(ctx, "workspace.diff.resolve")
	defer span.End()

	absPath, err := filepath.Abs(spec.WorktreePath)
	if err != nil {
		span.RecordError(err)
		return ResolvedSnapshotSpec{}, false, err
	}
	spec.WorktreePath = filepath.Clean(absPath)

	resolved := ResolvedSnapshotSpec{SnapshotSpec: spec}
	if spec.FromSHA != "" || spec.ToSHA != "" {
		if spec.FromSHA == "" || spec.ToSHA == "" {
			return ResolvedSnapshotSpec{}, false, errors.New("both diff range refs are required")
		}
		resolved.BaseRef = spec.FromSHA
		resolved.HeadRef = spec.ToSHA
	} else {
		if resolved.Base == "" {
			resolved.Base = BaseHead
		}
		var ok bool
		switch resolved.Base {
		case BaseMergeTarget:
			resolved.BaseRef, ok, err = worktreeMergeTargetBaseRef(
				ctx, resolved.WorktreePath, resolved.MergeTargetBranch,
			)
		default:
			resolved.BaseRef, ok, err = worktreeDiffBaseRef(
				ctx, resolved.WorktreePath, resolved.Base,
			)
			// A never-pushed branch on a local repository compares with
			// where it forked from the repository's checkout.
			if err == nil && !ok && resolved.Base == BasePushed && resolved.ProjectPath != "" {
				resolved.BaseRef, ok, err = worktreeForkPointBaseRef(
					ctx, resolved.WorktreePath, resolved.ProjectPath,
				)
			}
		}
		if err != nil || !ok {
			if err != nil {
				span.RecordError(err)
			}
			return ResolvedSnapshotSpec{}, ok, err
		}
		resolved.IncludeUntracked = true
	}

	resolved.BaseOID, err = resolveDiffOID(ctx, resolved.WorktreePath, resolved.BaseRef, "object")
	if err != nil {
		span.RecordError(err)
		return ResolvedSnapshotSpec{}, false, err
	}
	headRef := resolved.HeadRef
	if headRef == "" {
		headRef = "HEAD"
	}
	resolved.HeadOID, err = resolveDiffOID(ctx, resolved.WorktreePath, headRef, "commit")
	if err != nil {
		span.RecordError(err)
		return ResolvedSnapshotSpec{}, false, err
	}
	return resolved, true, nil
}

func resolveDiffOID(ctx context.Context, dir, ref, objectType string) (string, error) {
	out, err := worktreegit.Output(ctx, dir, "rev-parse", "--verify", ref+"^{"+objectType+"}")
	if err != nil {
		return "", fmt.Errorf("resolve diff ref %q: %w", ref, err)
	}
	oid := strings.TrimSpace(string(out))
	if oid == "" {
		return "", fmt.Errorf("resolve diff ref %q: empty object id", ref)
	}
	return oid, nil
}

func FingerprintSnapshot(
	ctx context.Context,
	resolved ResolvedSnapshotSpec,
) (Fingerprint, error) {
	ctx, span := workspaceDiffTracer.Start(ctx, "workspace.diff.fingerprint")
	defer span.End()

	current, ok, err := ResolveSnapshotSpec(ctx, resolved.SnapshotSpec)
	if err != nil {
		span.RecordError(err)
		return "", err
	}
	if !ok {
		return "", errors.New("diff base is no longer available")
	}

	h := sha256.New()
	if err := fingerprintDiffSpec(ctx, h, current); err != nil {
		span.RecordError(err)
		return "", err
	}
	if err := fingerprintDiffConfig(ctx, h, current.WorktreePath); err != nil {
		span.RecordError(err)
		return "", err
	}
	headRef := ""
	if !current.IncludeUntracked {
		headRef = current.HeadOID
	}
	rawOut, err := worktreegit.Output(
		ctx, current.WorktreePath, appendWorktreeHeadRef(
			gitclone.DiffArgs("--raw", "-z", "--no-renames", current.BaseOID), headRef,
		)...,
	)
	if err != nil {
		span.RecordError(err)
		return "", fmt.Errorf("fingerprint tracked changes: %w", err)
	}
	writeDiffFingerprintField(h, rawOut)
	changed := gitclone.ParseRawZ(rawOut)
	attributePaths := make([]string, 0, len(changed))
	for _, file := range changed {
		attributePaths = append(attributePaths, file.Path)
	}
	if !current.IncludeUntracked {
		if err := fingerprintPathAttributes(ctx, h, current.WorktreePath, attributePaths); err != nil {
			span.RecordError(err)
			return "", err
		}
		return Fingerprint(hex.EncodeToString(h.Sum(nil))), nil
	}
	if err := fingerprintSubmodules(ctx, h, current, changed); err != nil {
		span.RecordError(err)
		return "", err
	}
	untrackedOut, err := worktreegit.Output(
		ctx, current.WorktreePath,
		"ls-files", "--others", "--exclude-standard", "-z",
	)
	if err != nil {
		span.RecordError(err)
		return "", fmt.Errorf("fingerprint untracked changes: %w", err)
	}
	writeDiffFingerprintField(h, untrackedOut)
	paths := make(map[string]struct{})
	for _, file := range changed {
		// A deleted path has no content to read, and its directory may now be
		// a file or a symlink.
		if file.Status != "deleted" {
			paths[file.Path] = struct{}{}
		}
	}
	for part := range bytes.SplitSeq(untrackedOut, []byte{0}) {
		if len(part) > 0 {
			paths[string(part)] = struct{}{}
			attributePaths = append(attributePaths, string(part))
		}
	}
	if err := fingerprintPathAttributes(ctx, h, current.WorktreePath, attributePaths); err != nil {
		span.RecordError(err)
		return "", err
	}
	orderedPaths := make([]string, 0, len(paths))
	for path := range paths {
		orderedPaths = append(orderedPaths, path)
	}
	sort.Strings(orderedPaths)
	type pathFingerprint struct {
		encoded   []byte
		bytesRead int64
	}
	pathFingerprints := make([]pathFingerprint, len(orderedPaths))
	err = untrackedFileReads.run(ctx, orderedPaths, func(
		readCtx context.Context, index int, path string,
	) error {
		encoded, read, readErr := fingerprintWorktreePath(
			readCtx, current.WorktreePath, path,
		)
		if readErr != nil {
			return readErr
		}
		pathFingerprints[index] = pathFingerprint{encoded: encoded, bytesRead: read}
		return nil
	})
	if err != nil {
		span.RecordError(err)
		return "", err
	}
	var bytesRead int64
	for _, fingerprint := range pathFingerprints {
		_, _ = h.Write(fingerprint.encoded)
		bytesRead += fingerprint.bytesRead
	}
	span.SetAttributes(
		attribute.Int("workspace.diff.fingerprint_paths", len(orderedPaths)),
		attribute.Int64("workspace.diff.fingerprint_bytes_read", bytesRead),
	)
	return Fingerprint(hex.EncodeToString(h.Sum(nil))), nil
}

func fingerprintDiffSpec(ctx context.Context, h hash.Hash, current ResolvedSnapshotSpec) error {
	head, err := worktreegit.Output(ctx, current.WorktreePath, "rev-parse", "--symbolic-full-name", "HEAD")
	if err != nil {
		return fmt.Errorf("resolve symbolic HEAD: %w", err)
	}
	writeDiffFingerprintField(h, []byte("kenn-forge-workspace-diff-v1"))
	writeDiffFingerprintField(h, []byte(current.WorktreePath))
	writeDiffFingerprintField(h, []byte(current.BaseOID))
	writeDiffFingerprintField(h, []byte(current.HeadOID))
	writeDiffFingerprintField(h, head)
	writeDiffFingerprintField(h, []byte(current.Base))
	writeDiffFingerprintField(h, []byte(current.MergeTargetBranch))
	if current.HideWhitespace {
		writeDiffFingerprintField(h, []byte{1})
	} else {
		writeDiffFingerprintField(h, []byte{0})
	}
	return fingerprintRepositoryAttributes(ctx, h, current.WorktreePath)
}

func fingerprintRepositoryAttributes(
	ctx context.Context,
	h hash.Hash,
	dir string,
) error {
	out, err := worktreegit.Output(ctx, dir, "rev-parse", "--git-path", "info/attributes")
	if err != nil {
		return fmt.Errorf("resolve repository attributes: %w", err)
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		writeDiffFingerprintField(h, []byte("attributes-missing"))
		return nil
	}
	if err != nil {
		return fmt.Errorf("read repository attributes: %w", err)
	}
	writeDiffFingerprintField(h, data)
	return nil
}

// fingerprintDiffConfig covers the settings that change how Git renders a diff
// it already listed, such as diff.renameLimit, a diff driver or
// core.bigFileThreshold. Other sections stay out because Git rewrites them often,
// for example branch.* on every new upstream.
func fingerprintDiffConfig(ctx context.Context, h hash.Hash, dir string) error {
	out, err := worktreegit.Output(ctx, dir, "config", "-z", "--get-regexp", `^(core|diff|filter)\.`)
	// Git exits with 1 when no setting matches.
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
		err = nil
	}
	if err != nil {
		return fmt.Errorf("fingerprint diff config: %w", err)
	}
	writeDiffFingerprintField(h, out)
	return nil
}

// fingerprintPathAttributes covers the attributes in effect for each path,
// whichever file sets them. It leaves out paths whose directory was replaced,
// because Git would follow a symlink there and read attributes outside the worktree.
func fingerprintPathAttributes(ctx context.Context, h hash.Hash, dir string, paths []string) error {
	replaced := map[string]bool{".": false}
	var isReplaced func(string) bool
	isReplaced = func(parent string) bool {
		if known, ok := replaced[parent]; ok {
			return known
		}
		result := isReplaced(filepath.Dir(parent))
		if !result {
			info, err := os.Lstat(filepath.Join(dir, parent))
			result = err == nil && !info.IsDir()
		}
		replaced[parent] = result
		return result
	}
	var input []byte
	for _, path := range paths {
		if !isReplaced(filepath.Dir(filepath.FromSlash(path))) {
			input = append(append(input, path...), 0)
		}
	}
	if len(input) == 0 {
		return nil
	}
	out, err := worktreegit.OutputWithInput(
		ctx, dir, input, "-c", "core.fsmonitor=false", "check-attr", "-z", "--all", "--stdin",
	)
	if err != nil {
		return fmt.Errorf("fingerprint attributes: %w", err)
	}
	writeDiffFingerprintField(h, out)
	return nil
}

// fingerprintSubmodules covers the commit checked out in each changed submodule
// and whether it is dirty. git diff --raw reports neither.
func fingerprintSubmodules(
	ctx context.Context, h hash.Hash, resolved ResolvedSnapshotSpec, changed []gitclone.DiffFile,
) error {
	args := append([]string{"-c", "core.fsmonitor=false", "--literal-pathspecs"}, gitclone.DiffArgs(resolved.BaseOID, "--")...)
	pathspecStart := len(args)
	for _, file := range changed {
		if file.Raw.NewMode == "160000" {
			args = append(args, file.Path)
		}
	}
	if len(args) == pathspecStart {
		return nil
	}
	out, err := worktreegit.Output(ctx, resolved.WorktreePath, args...)
	if err != nil {
		return fmt.Errorf("fingerprint submodules: %w", err)
	}
	writeDiffFingerprintField(h, out)
	return nil
}

func fingerprintWorktreePath(ctx context.Context, dir, path string) ([]byte, int64, error) {
	clean, err := cleanWorktreeDiffPath(path)
	if err != nil {
		return nil, 0, err
	}
	var encoded bytes.Buffer
	writeDiffFingerprintField(&encoded, []byte(clean))
	fullPath := filepath.Join(dir, filepath.FromSlash(clean))
	opened, err := worktreegit.OpenPath(dir, clean)
	if errors.Is(err, os.ErrNotExist) {
		writeDiffFingerprintField(&encoded, []byte("missing"))
		return encoded.Bytes(), 0, nil
	}
	if errors.Is(err, worktreegit.ErrPathNotRegular) {
		writeDiffFingerprintField(&encoded, []byte("nonregular"))
		return encoded.Bytes(), 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	if opened.File == nil {
		writeDiffFingerprintField(&encoded, []byte("symlink"))
		writeDiffFingerprintField(&encoded, []byte(opened.SymlinkTarget))
		return encoded.Bytes(), 0, nil
	}
	defer opened.File.Close()
	writeDiffFingerprintField(&encoded, []byte(opened.Info.Mode().String()))
	digest, bytesRead, err := diffContentDigestFile(ctx, fullPath, opened.File, opened.Info)
	if err != nil {
		return nil, 0, err
	}
	writeDiffFingerprintField(&encoded, digest[:])
	return encoded.Bytes(), bytesRead, nil
}

func diffContentDigest(ctx context.Context, path string) ([sha256.Size]byte, int64, error) {
	file, info, err := worktreegit.OpenRegularFile(path)
	if err != nil {
		return [sha256.Size]byte{}, 0, err
	}
	defer file.Close()
	return diffContentDigestFile(ctx, path, file, info)
}

func diffContentDigestFile(
	ctx context.Context,
	cacheKey string,
	file *os.File,
	info os.FileInfo,
) ([sha256.Size]byte, int64, error) {
	identity := fmt.Sprintf(
		"%d|%d|%s|%#v",
		info.Size(), info.ModTime().UnixNano(), info.Mode(), info.Sys(),
	)
	now := time.Now()
	diffContentDigests.Lock()
	if cached, ok := diffContentDigests.entries[cacheKey]; ok && cached.identity == identity {
		cached.usedAt = now
		diffContentDigests.entries[cacheKey] = cached
		diffContentDigests.Unlock()
		return cached.digest, 0, nil
	}
	diffContentDigests.Unlock()

	digestHash := sha256.New()
	bytesRead, err := hashDiffContent(ctx, digestHash, file)
	if err != nil {
		return [sha256.Size]byte{}, bytesRead, err
	}
	var digest [sha256.Size]byte
	copy(digest[:], digestHash.Sum(nil))

	diffContentDigests.Lock()
	diffContentDigests.entries[cacheKey] = diffContentDigestEntry{
		identity: identity,
		digest:   digest,
		usedAt:   now,
	}
	if len(diffContentDigests.entries) > maxDiffContentDigestEntries {
		var oldestPath string
		var oldest time.Time
		for candidatePath, candidate := range diffContentDigests.entries {
			if oldestPath == "" || candidate.usedAt.Before(oldest) {
				oldestPath = candidatePath
				oldest = candidate.usedAt
			}
		}
		delete(diffContentDigests.entries, oldestPath)
	}
	diffContentDigests.Unlock()
	return digest, bytesRead, nil
}

func hashDiffContent(ctx context.Context, destination hash.Hash, file *os.File) (int64, error) {
	buffer := make([]byte, 128<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		read, err := file.Read(buffer)
		if read > 0 {
			written, writeErr := destination.Write(buffer[:read])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != read {
				return total, errors.New("short diff fingerprint hash write")
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
	}
}

func writeDiffFingerprintField(w io.Writer, value []byte) {
	var size [8]byte
	binary.LittleEndian.PutUint64(size[:], uint64(len(value)))
	_, _ = w.Write(size[:])
	_, _ = w.Write(value)
}

func PrepareSnapshot(
	ctx context.Context,
	resolved ResolvedSnapshotSpec,
) (*gitclone.DiffResult, error) {
	ctx, span := workspaceDiffTracer.Start(ctx, "workspace.diff.prepare")
	defer span.End()
	headRef := ""
	if !resolved.IncludeUntracked {
		headRef = resolved.HeadOID
	}
	result, err := worktreeDiffFromRefsPath(
		ctx,
		resolved.WorktreePath,
		resolved.BaseOID,
		headRef,
		resolved.HideWhitespace,
		"",
		resolved.IncludeUntracked,
	)
	if err != nil {
		span.RecordError(err)
		return nil, err
	}
	span.SetAttributes(attribute.Int("workspace.diff.file_count", len(result.Files)))
	return result, nil
}

func ReadSnapshotFile(
	ctx context.Context,
	resolved ResolvedSnapshotSpec,
	file gitclone.DiffFile,
	side string,
	maxBytes int64,
) (*gitclone.FileContent, error) {
	ref := resolved.HeadOID
	previewPath := file.Path
	useWorktree := resolved.IncludeUntracked
	switch side {
	case "old":
		if file.Status == "added" {
			return nil, gitclone.ErrNotFound
		}
		ref = resolved.BaseOID
		previewPath = file.OldPath
		if previewPath == "" {
			previewPath = file.Path
		}
		useWorktree = false
	case "new":
		if file.Status == "deleted" {
			return nil, gitclone.ErrNotFound
		}
	case "":
		if file.Status == "deleted" {
			ref = resolved.BaseOID
			previewPath = file.OldPath
			if previewPath == "" {
				previewPath = file.Path
			}
			useWorktree = false
		}
	default:
		return nil, errors.New("side must be old or new")
	}

	previewPath, err := cleanWorktreeDiffPath(previewPath)
	if err != nil {
		return nil, err
	}
	if useWorktree {
		return readWorktreeFileContent(resolved.WorktreePath, previewPath, maxBytes)
	}
	return worktreeBlobContent(ctx, resolved.WorktreePath, ref, previewPath, maxBytes)
}
