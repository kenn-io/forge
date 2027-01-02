package gitclone

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	providerplatform "go.kenn.io/forge/platform"

	"go.kenn.io/forge/internal/procutil"
	"golang.org/x/sync/errgroup"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

const (
	RepoBrowserRefLimit            = 1000
	RepoBrowserTreeEntryLimit      = 20000
	RepoBrowserBlobSizeLimit       = 1 << 20
	RepoBrowserLastChangedBatchMax = 250
	RepoBrowserLastChangedLogLimit = 500
	RepoBrowserHistoryLimit        = 50
	repoBrowserMarkerFile          = ".kenn-forge-repo-browser"
	repoBrowserTagRefNamespace     = "refs/kenn-forge/repo-browser/tags"
	repoBrowserTagRefPrefix        = repoBrowserTagRefNamespace + "/"
	repoBrowserTagRefspec          = "+refs/tags/*:" + repoBrowserTagRefPrefix + "*"
)

var (
	ErrUnsafePath           = errors.New("unsafe repo browser path")
	ErrTooManyPaths         = errors.New("too many repo browser paths")
	ErrTooLargeAsset        = errors.New("repo browser asset too large")
	ErrUnsupportedAsset     = errors.New("unsupported repo browser asset type")
	ErrGitLFSAsset          = errors.New("repo browser asset is stored in git lfs")
	ErrCommitOutOfScope     = errors.New("repo browser commit outside selected file history")
	ErrInvalidHistoryOffset = errors.New("invalid repo browser history offset")
)

// RemoveOldRepoBrowserCaches removes browser-only clones left by older releases.
func (m *Manager) RemoveOldRepoBrowserCaches() {
	entries, err := os.ReadDir(m.baseDir)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		slog.Warn("failed to list old repo browser caches", "path", m.baseDir, "err", err)
		return
	}
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), "repo-browser-")
		if !entry.IsDir() || !ok || len(suffix) != 16 || strings.Trim(suffix, "0123456789abcdef") != "" {
			continue
		}
		cachePath := filepath.Join(m.baseDir, entry.Name())
		if err := os.RemoveAll(cachePath); err != nil {
			slog.Warn("failed to remove old repo browser cache", "path", cachePath, "err", err)
			continue
		}
		slog.Info("removed old repo browser cache", "path", cachePath)
	}
}

type RepoBrowserRefType string

const (
	RepoBrowserRefBranch RepoBrowserRefType = "branch"
	RepoBrowserRefTag    RepoBrowserRefType = "tag"
	RepoBrowserRefCommit RepoBrowserRefType = "commit"
)

type RepoBrowserRepoRef struct {
	Provider string
	Host     string
	Owner    string
	Name     string
	RepoPath string
	// Key is the provider's repository key. Browser clone storage
	// partitions on it so a reused owner/name path never serves the
	// displaced repository's cached refs or objects. Zero for repositories
	// without a verified identity, which keep path-scoped storage.
	Key       providerplatform.RepositoryKey
	RemoteURL string
	// RequireCredential marks federation-node clones whose network work must
	// never fall back to anonymous access if the exact route disappears.
	RequireCredential bool
}

type RepoBrowserRef struct {
	Type         RepoBrowserRefType `json:"type" doc:"Selected ref type: branch, tag, or commit."`
	Name         string             `json:"name" doc:"Selected branch or tag name. Commit refs leave this empty."`
	SHA          string             `json:"sha" doc:"Resolved commit SHA used for the read."`
	RequestedSHA string             `json:"requested_sha,omitempty" doc:"Caller-supplied branch or tag SHA when it differs from the resolved SHA."`
	Stale        bool               `json:"stale" doc:"True when a caller-supplied branch or tag SHA no longer matches the current ref target."`
}

type RepoBrowserTreeEntry struct {
	Path string `json:"path"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

type RepoBrowserBlob struct {
	Path      string `json:"path"`
	SHA       string `json:"sha"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type"`
	Encoding  string `json:"encoding"`
	Content   string `json:"content"`
	Binary    bool   `json:"binary"`
	TooLarge  bool   `json:"too_large"`
	GitLFS    bool   `json:"git_lfs,omitempty"`
}

type RepoBrowserCommit struct {
	SHA         string    `json:"sha"`
	Subject     string    `json:"subject"`
	Body        string    `json:"body"`
	AuthorName  string    `json:"author_name"`
	AuthorEmail string    `json:"author_email"`
	AuthoredAt  time.Time `json:"authored_at"`
}

// SetRepoBrowserRefLimitForTesting overrides RepoBrowserRefLimit on this
// Manager instance. Non-positive values keep the package default.
func (m *Manager) SetRepoBrowserRefLimitForTesting(limit int) {
	m.repoBrowserRefLimit = limit
}

func (m *Manager) repoBrowserRefCap() int {
	if m.repoBrowserRefLimit > 0 {
		return m.repoBrowserRefLimit
	}
	return RepoBrowserRefLimit
}

func (m *Manager) ListRepoBrowserRefs(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	defaultBranch string,
) ([]RepoBrowserRef, RepoBrowserRef, bool, error) {
	dir, err := m.repoBrowserClonePath(repo)
	if err != nil {
		return nil, RepoBrowserRef{}, false, err
	}
	refLimit := m.repoBrowserRefCap()
	// Fetch branches and tags independently and merge them with a reserved
	// share for each kind so neither >= refLimit branches nor >= refLimit tags
	// crowd the other out. Request one extra branch ref beyond refLimit+1 so
	// refs/remotes/origin/HEAD (filtered in parseRepoBrowserRefs without
	// --exclude for Git < 2.42 compatibility) cannot hide branch truncation.
	branchOut, err := m.git(ctx, dir,
		"for-each-ref",
		"--count="+strconv.Itoa(refLimit+2),
		"--sort=refname",
		"--format=%(refname)%00%(objectname)%00%(*objectname)",
		"refs/remotes/origin",
	)
	if err != nil {
		return nil, RepoBrowserRef{}, false, fmt.Errorf("list repo browser branches: %w", err)
	}
	tagOut, err := m.git(ctx, dir,
		"for-each-ref",
		"--count="+strconv.Itoa(refLimit+1),
		"--sort=refname",
		"--format=%(refname)%00%(objectname)%00%(*objectname)",
		repoBrowserTagRefNamespace,
	)
	if err != nil {
		return nil, RepoBrowserRef{}, false, fmt.Errorf("list repo browser tags: %w", err)
	}
	refs, truncated := mergeRepoBrowserRefs(parseRepoBrowserRefs(branchOut), parseRepoBrowserRefs(tagOut), refLimit)
	branch, sha, err := m.resolveRepoBrowserDefaultBranch(ctx, repo, defaultBranch)
	if err != nil {
		sortRepoBrowserRefs(refs)
		return refs, RepoBrowserRef{}, truncated, err
	}
	defaultRef := RepoBrowserRef{Type: RepoBrowserRefBranch, Name: branch, SHA: sha}
	if truncated && defaultRef.Name != "" && refLimit > 0 {
		refs = ensureDefaultBranchRef(refs, defaultRef, refLimit)
	}
	sortRepoBrowserRefs(refs)
	return refs, defaultRef, truncated, nil
}

func sortRepoBrowserRefs(refs []RepoBrowserRef) {
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Type != refs[j].Type {
			return refs[i].Type < refs[j].Type
		}
		return refs[i].Name < refs[j].Name
	})
}

func ensureDefaultBranchRef(refs []RepoBrowserRef, defaultRef RepoBrowserRef, limit int) []RepoBrowserRef {
	for _, ref := range refs {
		if ref.Type == RepoBrowserRefBranch && ref.Name == defaultRef.Name {
			return refs
		}
	}
	if len(refs) < limit {
		return append(refs, defaultRef)
	}
	// Replace the last retained branch so the total cap and reserved tag slots stay intact.
	for i := len(refs) - 1; i >= 0; i-- {
		if refs[i].Type == RepoBrowserRefBranch {
			refs[i] = defaultRef
			return refs
		}
	}
	return refs
}

func parseRepoBrowserRefs(out []byte) []RepoBrowserRef {
	var refs []RepoBrowserRef
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), 1024*1024)
	for scanner.Scan() {
		parts := strings.Split(scanner.Text(), "\x00")
		if len(parts) < 2 {
			continue
		}
		refName := parts[0]
		sha := parts[1]
		if len(parts) > 2 && parts[2] != "" {
			sha = parts[2]
		}
		switch {
		case refName == "refs/remotes/origin/HEAD":
			continue
		case strings.HasPrefix(refName, "refs/remotes/origin/"):
			name := strings.TrimPrefix(refName, "refs/remotes/origin/")
			if name != "" {
				refs = append(refs, RepoBrowserRef{Type: RepoBrowserRefBranch, Name: name, SHA: sha})
			}
		case strings.HasPrefix(refName, repoBrowserTagRefPrefix):
			name := strings.TrimPrefix(refName, repoBrowserTagRefPrefix)
			if name != "" {
				refs = append(refs, RepoBrowserRef{Type: RepoBrowserRefTag, Name: name, SHA: sha})
			}
		}
	}
	return refs
}

// mergeRepoBrowserRefs combines branches and tags up to limit total entries.
// When both exceed half the limit, each keeps its half; any unused share from
// one kind rolls over to the other.
func mergeRepoBrowserRefs(branches, tags []RepoBrowserRef, limit int) ([]RepoBrowserRef, bool) {
	if limit <= 0 {
		return nil, len(branches) > 0 || len(tags) > 0
	}
	if len(branches)+len(tags) <= limit {
		refs := make([]RepoBrowserRef, 0, len(branches)+len(tags))
		refs = append(refs, branches...)
		refs = append(refs, tags...)
		return refs, false
	}
	tagQuota := limit / 2
	branchQuota := limit - tagQuota
	branchTake := min(len(branches), branchQuota)
	tagTake := min(len(tags), tagQuota)
	remaining := limit - branchTake - tagTake
	if remaining > 0 {
		extraBranches := min(len(branches)-branchTake, remaining)
		branchTake += extraBranches
		remaining -= extraBranches
	}
	if remaining > 0 {
		extraTags := min(len(tags)-tagTake, remaining)
		tagTake += extraTags
	}
	refs := make([]RepoBrowserRef, 0, branchTake+tagTake)
	if len(branches) > 0 {
		refs = append(refs, branches[:branchTake]...)
	}
	if len(tags) > 0 {
		refs = append(refs, tags[:tagTake]...)
	}
	return refs, true
}

func (m *Manager) ListRepoBrowserTree(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	ref RepoBrowserRef,
) ([]RepoBrowserTreeEntry, bool, error) {
	dir, sha, _, err := m.resolveRepoBrowserRef(ctx, repo, ref)
	if err != nil {
		return nil, false, err
	}
	return m.listRepoBrowserTreeEntries(ctx, dir, sha)
}

func (m *Manager) listRepoBrowserTreeEntries(
	ctx context.Context,
	dir string,
	sha string,
) ([]RepoBrowserTreeEntry, bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := newGitRunner().Command(ctx, dir,
		"ls-tree", "-r", "-z", "-l", "--full-tree", "--end-of-options", sha,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, fmt.Errorf("list repo browser tree pipe: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	release, err := procutil.TryAcquire(ctx, "git subprocess capacity")
	if err != nil {
		return nil, false, err
	}
	defer release()

	if err := cmd.Start(); err != nil {
		return nil, false, fmt.Errorf("list repo browser tree start: %w", err)
	}

	entries, truncated, readErr := readRepoBrowserTreeEntries(stdout, RepoBrowserTreeEntryLimit, cancel)
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, false, fmt.Errorf("list repo browser tree read: %w", readErr)
	}
	if waitErr != nil && !truncated {
		return nil, false, fmt.Errorf("list repo browser tree: %w", wrapGitError(waitErr, stderr.Bytes()))
	}
	SortRepoBrowserTree(entries)
	return entries, truncated, nil
}

func readRepoBrowserTreeEntries(
	r io.Reader,
	limit int,
	cancel context.CancelFunc,
) ([]RepoBrowserTreeEntry, bool, error) {
	reader := bufio.NewReader(r)
	entries := make([]RepoBrowserTreeEntry, 0, limit)
	for {
		record, err := reader.ReadBytes(0)
		if len(record) > 0 {
			record = bytes.TrimSuffix(record, []byte{0})
			if entry, ok := parseRepoBrowserTreeRecord(record); ok {
				if len(entries) == limit {
					cancel()
					return entries, true, nil
				}
				entries = append(entries, entry)
			}
		}
		if errors.Is(err, io.EOF) {
			return entries, false, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}

func parseRepoBrowserTreeRecord(record []byte) (RepoBrowserTreeEntry, bool) {
	if len(record) == 0 {
		return RepoBrowserTreeEntry{}, false
	}
	header, pathBytes, ok := bytes.Cut(record, []byte{'\t'})
	if !ok {
		return RepoBrowserTreeEntry{}, false
	}
	fields := strings.Fields(string(header))
	if len(fields) < 4 {
		return RepoBrowserTreeEntry{}, false
	}
	size := int64(0)
	if fields[3] != "-" {
		size, _ = strconv.ParseInt(fields[3], 10, 64)
	}
	entry := RepoBrowserTreeEntry{
		Path: string(pathBytes),
		Type: fields[1],
		Size: size,
	}
	if !utf8.Valid(pathBytes) {
		entry.Path = unavailableRepoBrowserPath(pathBytes)
		entry.Type = repoBrowserUnavailableEntry
	}
	return entry, true
}

// repoBrowserUnavailableEntry is the type of any entry whose name JSON cannot carry.
const repoBrowserUnavailableEntry = "unavailable"

// unavailableRepoBrowserPath spells each byte that is not UTF-8 as NUL and \xNN.
// Git paths never contain NUL and cleanRepoBrowserPath refuses it, so the result
// is unique to its raw name and cannot open another file at any ref.
func unavailableRepoBrowserPath(raw []byte) string {
	var out strings.Builder
	for len(raw) > 0 {
		r, size := utf8.DecodeRune(raw)
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(&out, "\x00\\x%02X", raw[0])
		} else {
			out.Write(raw[:size])
		}
		raw = raw[size:]
	}
	return out.String()
}

func SortRepoBrowserTree(entries []RepoBrowserTreeEntry) {
	sort.Slice(entries, func(i, j int) bool {
		return compareDiffFilePaths(entries[i].Path, entries[j].Path) < 0
	})
}

func (m *Manager) ReadRepoBrowserBlob(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	ref RepoBrowserRef,
	pathName string,
) (RepoBrowserBlob, error) {
	return m.readRepoBrowserBlob(ctx, repo, ref, pathName, false)
}

func (m *Manager) ReadRepoBrowserAsset(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	ref RepoBrowserRef,
	pathName string,
) (RepoBrowserBlob, error) {
	blob, err := m.readRepoBrowserBlob(ctx, repo, ref, pathName, true)
	if err != nil {
		return RepoBrowserBlob{}, err
	}
	if blob.TooLarge {
		return RepoBrowserBlob{}, fmt.Errorf("%w: %w", ErrTooLargeAsset, ErrTooLarge)
	}
	if blob.GitLFS {
		return RepoBrowserBlob{}, ErrGitLFSAsset
	}
	if !repoBrowserAssetMediaTypeAllowed(blob.MediaType) {
		return RepoBrowserBlob{}, fmt.Errorf("%w: %s", ErrUnsupportedAsset, blob.MediaType)
	}
	return blob, nil
}

const maxGitLFSPointerBytes = 1024

// IsGitLFSPointer reports whether data is a Git LFS v1 pointer file.
func IsGitLFSPointer(data []byte) bool {
	if len(data) == 0 || len(data) > maxGitLFSPointerBytes {
		return false
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	if !strings.HasPrefix(text, "version https://git-lfs.github.com/spec/v1\n") {
		return false
	}
	var hasOID, hasSize bool
	for line := range strings.SplitSeq(text, "\n") {
		if line == "" {
			continue
		}
		if oid, ok := strings.CutPrefix(line, "oid sha256:"); ok {
			if len(oid) == 64 && IsFullHexSHA(oid) {
				hasOID = true
			}
		} else if sizeStr, ok := strings.CutPrefix(line, "size "); ok {
			if n, err := strconv.ParseInt(sizeStr, 10, 64); err == nil && n >= 0 {
				hasSize = true
			}
		}
	}
	return hasOID && hasSize
}

func (m *Manager) readRepoBrowserBlob(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	ref RepoBrowserRef,
	pathName string,
	asset bool,
) (RepoBrowserBlob, error) {
	cleanPath, err := cleanRepoBrowserPath(pathName)
	if err != nil {
		return RepoBrowserBlob{}, err
	}
	dir, sha, _, err := m.resolveRepoBrowserRef(ctx, repo, ref)
	if err != nil {
		return RepoBrowserBlob{}, err
	}
	entry, err := m.lookupRepoBrowserTreeEntry(ctx, dir, sha, cleanPath)
	if err != nil {
		return RepoBrowserBlob{}, err
	}
	if entry.Type != "blob" {
		return RepoBrowserBlob{}, fmt.Errorf("%w: %s", ErrNotFound, cleanPath)
	}
	blob := RepoBrowserBlob{
		Path:      cleanPath,
		SHA:       entry.SHA,
		Size:      entry.Size,
		MediaType: mediaTypeForRepoBrowserPath(cleanPath),
	}
	if blob.Size > RepoBrowserBlobSizeLimit {
		blob.TooLarge = true
		return blob, nil
	}
	data, err := m.git(ctx, dir, "cat-file", "blob", entry.SHA)
	if err != nil {
		return RepoBrowserBlob{}, fmt.Errorf("read repo browser blob %s: %w", cleanPath, err)
	}
	if IsGitLFSPointer(data) {
		blob.GitLFS = true
		blob.MediaType = "text/plain; charset=utf-8"
		blob.Encoding = "utf-8"
		blob.Content = string(data)
		return blob, nil
	}
	if blob.MediaType == "" {
		blob.MediaType = http.DetectContentType(data)
	}
	if asset {
		blob.Binary = bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data)
		blob.Encoding = "utf-8"
		blob.Content = string(data)
		return blob, nil
	}
	encoding, content, ok := decodeRepoBrowserText(data, blob.MediaType)
	if !ok {
		blob.Binary = true
		return blob, nil
	}
	blob.Encoding = encoding
	blob.Content = content
	return blob, nil
}

func decodeRepoBrowserText(data []byte, mediaType string) (encoding, content string, ok bool) {
	if bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
		return "utf-8", string(data), true
	}
	if isBinaryMediaType(mediaType) {
		return "", "", false
	}
	if decoded, matched := decodeUTF16WithBOM(data); matched {
		return "utf-16", decoded, true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", "", false
	}
	if !looksLikeLegacyText(data) {
		return "", "", false
	}
	if decoded, err := charmap.Windows1252.NewDecoder().Bytes(data); err == nil {
		return "windows-1252", string(decoded), true
	}
	if decoded, err := charmap.ISO8859_1.NewDecoder().Bytes(data); err == nil {
		return "iso-8859-1", string(decoded), true
	}
	return "", "", false
}

func decodeUTF16WithBOM(data []byte) (string, bool) {
	if len(data) < 2 || len(data)%2 != 0 {
		return "", false
	}
	var endian unicode.Endianness
	switch {
	case data[0] == 0xFF && data[1] == 0xFE:
		endian = unicode.LittleEndian
	case data[0] == 0xFE && data[1] == 0xFF:
		endian = unicode.BigEndian
	default:
		return "", false
	}
	decoded, err := unicode.UTF16(endian, unicode.ExpectBOM).NewDecoder().Bytes(data)
	if err != nil || bytes.IndexByte(decoded, 0) >= 0 || !utf8.Valid(decoded) {
		return "", false
	}
	if !looksLikeLegacyText(decoded) {
		return "", false
	}
	return string(decoded), true
}

func looksLikeLegacyText(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	controlCount := 0
	for _, b := range data {
		if b == 0 {
			return false
		}
		if (b < 0x20 && b != '\t' && b != '\n' && b != '\v' && b != '\f' && b != '\r' && b != 0x1b) || b == 0x7f {
			controlCount++
		}
	}
	return controlCount*20 <= len(data)
}

func isBinaryMediaType(mediaType string) bool {
	typ, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		typ = mediaType
	}
	typ = strings.ToLower(strings.TrimSpace(typ))
	if typ == "image/svg+xml" {
		return false
	}
	return strings.HasPrefix(typ, "image/") ||
		strings.HasPrefix(typ, "audio/") ||
		strings.HasPrefix(typ, "video/") ||
		strings.HasPrefix(typ, "font/") ||
		typ == "application/pdf" ||
		typ == "application/zip" ||
		typ == "application/gzip" ||
		typ == "application/wasm"
}

type repoBrowserTreeEntryLookup struct {
	Path string
	Type string
	SHA  string
	Size int64
}

func (m *Manager) lookupRepoBrowserTreeEntry(
	ctx context.Context,
	dir, sha, pathName string,
) (repoBrowserTreeEntryLookup, error) {
	out, err := m.git(ctx, dir,
		"ls-tree", "-z", "-l", "--full-tree", "--end-of-options", sha, "--", literalRepoBrowserPathspec(pathName),
	)
	if err != nil {
		return repoBrowserTreeEntryLookup{}, fmt.Errorf("lookup repo browser path %s: %w", pathName, err)
	}
	for record := range bytes.SplitSeq(out, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		header, pathBytes, ok := bytes.Cut(record, []byte{'\t'})
		if !ok || string(pathBytes) != pathName {
			continue
		}
		fields := strings.Fields(string(header))
		if len(fields) < 4 {
			continue
		}
		size := int64(0)
		if fields[3] != "-" {
			size, _ = strconv.ParseInt(fields[3], 10, 64)
		}
		return repoBrowserTreeEntryLookup{
			Path: pathName,
			Type: fields[1],
			SHA:  fields[2],
			Size: size,
		}, nil
	}
	return repoBrowserTreeEntryLookup{}, fmt.Errorf("%w: %s", ErrNotFound, pathName)
}

func (m *Manager) RepoBrowserLastChanged(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	ref RepoBrowserRef,
	paths []string,
) (map[string]RepoBrowserCommit, error) {
	if len(paths) > RepoBrowserLastChangedBatchMax {
		return nil, ErrTooManyPaths
	}
	cleanPaths := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, pathName := range paths {
		cleanPath, err := cleanRepoBrowserPath(pathName)
		if err != nil {
			return nil, err
		}
		if seen[cleanPath] {
			continue
		}
		seen[cleanPath] = true
		cleanPaths = append(cleanPaths, cleanPath)
	}
	if len(cleanPaths) == 0 {
		return map[string]RepoBrowserCommit{}, nil
	}
	dir, sha, _, err := m.resolveRepoBrowserRef(ctx, repo, ref)
	if err != nil {
		return nil, err
	}
	args := []string{
		"log",
		"-z",
		// A user's log.follow applies when a batch has a single path.
		"--no-follow",
		// Walk the first-parent chain and diff each merge against its first
		// parent. Any path untouched across earlier merges agrees with a
		// single-path walk; a path changed at a merge falls back to a
		// single-path walk starting at that merge commit.
		"--first-parent",
		"-m",
		"--max-count=" + strconv.Itoa(RepoBrowserLastChangedLogLimit),
		"--format=" + repoBrowserLastChangedCommitFormat,
		"--no-renames",
		"--name-only",
		"--end-of-options",
		sha,
		"--",
	}
	for _, cleanPath := range cleanPaths {
		args = append(args, literalRepoBrowserPathspec(cleanPath))
	}
	out, err := m.git(ctx, dir, args...)
	if err != nil {
		return nil, fmt.Errorf("repo browser last changed: %w", err)
	}
	changed, mergeStarts, err := parseRepoBrowserLastChanged(out, seen)
	if err != nil {
		return nil, err
	}
	// Paths that changed at a merge or fell past the bounded first-parent log
	// need their own single-path walk. Starting from the merge where the path
	// changed avoids re-walking earlier commits.
	var missing []string
	for _, cleanPath := range cleanPaths {
		if _, ok := changed[cleanPath]; !ok {
			missing = append(missing, cleanPath)
		}
	}
	var mu sync.Mutex
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(repoBrowserLastChangedFallbackConcurrency)
	for _, cleanPath := range missing {
		startSHA := sha
		if mergeSHA, ok := mergeStarts[cleanPath]; ok {
			startSHA = mergeSHA
		}
		group.Go(func() error {
			commit, ok, err := m.repoBrowserLastChangedForPath(groupCtx, dir, startSHA, cleanPath)
			if err != nil || !ok {
				return err
			}
			mu.Lock()
			changed[cleanPath] = commit
			mu.Unlock()
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	return changed, nil
}

// repoBrowserLastChangedFallbackConcurrency bounds the per-path history walks
// one last-changed request runs at once, leaving most of the shared
// subprocess limiter to other work.
const repoBrowserLastChangedFallbackConcurrency = 8

// parseRepoBrowserLastChanged returns the first commit listed for each wanted
// path along the first-parent chain. Non-merge hits settle the path directly;
// merge hits are recorded in mergeStarts so callers can run a single-path walk
// starting at that merge commit.
func parseRepoBrowserLastChanged(
	out []byte,
	wanted map[string]bool,
) (map[string]RepoBrowserCommit, map[string]string, error) {
	changed := make(map[string]RepoBrowserCommit, len(wanted))
	mergeStarts := make(map[string]string)
	seen := make(map[string]bool, len(wanted))
	var current RepoBrowserCommit
	var isMerge bool
	for part := range bytes.SplitSeq(out, []byte{0}) {
		token := strings.TrimPrefix(string(part), "\n")
		if line, ok := strings.CutPrefix(token, repoBrowserLastChangedCommitMark); ok {
			parents, line, _ := strings.Cut(line, "\x1f")
			commit, err := parseRepoBrowserCommitLine(line)
			if err != nil {
				return nil, nil, err
			}
			current = commit
			isMerge = strings.Contains(parents, " ")
			continue
		}
		if wanted[token] && !seen[token] {
			seen[token] = true
			if isMerge {
				mergeStarts[token] = current.SHA
			} else {
				changed[token] = current
			}
		}
		if len(seen) == len(wanted) {
			break
		}
	}
	return changed, mergeStarts, nil
}

func (m *Manager) repoBrowserLastChangedForPath(
	ctx context.Context,
	dir string,
	sha string,
	pathName string,
) (RepoBrowserCommit, bool, error) {
	out, err := m.git(ctx, dir,
		"log",
		"--no-follow",
		"--max-count=1",
		"--format="+repoBrowserCommitFormat,
		"--end-of-options",
		sha,
		"--",
		literalRepoBrowserPathspec(pathName),
	)
	if err != nil {
		return RepoBrowserCommit{}, false, fmt.Errorf("repo browser last changed %s: %w", pathName, err)
	}
	commits, err := parseRepoBrowserCommitLines(out)
	if err != nil {
		return RepoBrowserCommit{}, false, err
	}
	if len(commits) == 0 {
		return RepoBrowserCommit{}, false, nil
	}
	return commits[0], true, nil
}

func (m *Manager) RepoBrowserFileHistory(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	ref RepoBrowserRef,
	pathName string,
	offset int,
) ([]RepoBrowserCommit, bool, error) {
	if offset < 0 {
		return nil, false, ErrInvalidHistoryOffset
	}
	cleanPath, err := cleanRepoBrowserPath(pathName)
	if err != nil {
		return nil, false, err
	}
	dir, sha, _, err := m.resolveRepoBrowserRef(ctx, repo, ref)
	if err != nil {
		return nil, false, err
	}
	entry, err := m.lookupRepoBrowserTreeEntry(ctx, dir, sha, cleanPath)
	if err != nil {
		return nil, false, err
	}
	if entry.Type != "blob" {
		return nil, false, fmt.Errorf("%w: %s", ErrNotFound, cleanPath)
	}
	args := []string{
		"log",
		// log.follow would list commits from before a rename, which do not touch
		// this path, and leave out merges that edited the file.
		"--no-follow",
		"--max-count=" + strconv.Itoa(RepoBrowserHistoryLimit+1),
	}
	if offset > 0 {
		args = append(args, "--skip="+strconv.Itoa(offset))
	}
	args = append(args,
		"--format="+repoBrowserCommitFormat,
		"--end-of-options",
		sha,
		"--",
		literalRepoBrowserPathspec(cleanPath),
	)
	out, err := m.git(ctx, dir, args...)
	if err != nil {
		return nil, false, fmt.Errorf("repo browser file history %s: %w", cleanPath, err)
	}
	commits, err := parseRepoBrowserCommitLines(out)
	if err != nil {
		return nil, false, err
	}
	if len(commits) > RepoBrowserHistoryLimit {
		return commits[:RepoBrowserHistoryLimit], true, nil
	}
	return commits, false, nil
}

func (m *Manager) RepoBrowserCommitDetail(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	root RepoBrowserRef,
	pathName string,
	sha string,
) (RepoBrowserCommit, error) {
	cleanPath, err := cleanRepoBrowserPath(pathName)
	if err != nil {
		return RepoBrowserCommit{}, err
	}
	if !IsFullHexSHA(sha) {
		return RepoBrowserCommit{}, fmt.Errorf("%w: %s", ErrNotFound, sha)
	}
	dir, rootSHA, _, err := m.resolveRepoBrowserRef(ctx, repo, root)
	if err != nil {
		return RepoBrowserCommit{}, err
	}
	commitSHA, err := m.resolveRefInDir(ctx, dir, sha)
	if err != nil {
		return RepoBrowserCommit{}, err
	}
	inScope, err := m.repoBrowserCommitTouchesPath(ctx, dir, rootSHA, cleanPath, commitSHA)
	if err != nil {
		return RepoBrowserCommit{}, err
	}
	if !inScope {
		return RepoBrowserCommit{}, fmt.Errorf("%w: %s", ErrCommitOutOfScope, sha)
	}
	out, err := m.git(ctx, dir,
		"show", "-s", "--format="+repoBrowserCommitDetailFormat, "--end-of-options", commitSHA,
	)
	if err != nil {
		return RepoBrowserCommit{}, fmt.Errorf("repo browser commit detail %s: %w", sha, err)
	}
	commit, err := parseRepoBrowserCommitDetail(out)
	if err != nil {
		return RepoBrowserCommit{}, err
	}
	if commit.SHA == "" {
		return RepoBrowserCommit{}, fmt.Errorf("%w: %s", ErrNotFound, sha)
	}
	return commit, nil
}

func (m *Manager) repoBrowserCommitTouchesPath(
	ctx context.Context,
	dir string,
	rootSHA string,
	pathName string,
	sha string,
) (bool, error) {
	if _, err := m.git(ctx, dir, "merge-base", "--is-ancestor", sha, rootSHA); err != nil {
		if code, ok := gitExitCode(err); ok && code == 1 {
			return false, nil
		}
		return false, fmt.Errorf("repo browser commit ancestry %s: %w", sha, err)
	}
	out, err := m.git(ctx, dir,
		"diff-tree",
		"--no-commit-id",
		"--name-only",
		"-r",
		"-m",
		"-z",
		"--root",
		sha,
		"--",
		literalRepoBrowserPathspec(pathName),
	)
	if err != nil {
		return false, fmt.Errorf("repo browser commit scope %s: %w", pathName, err)
	}
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if string(entry) == pathName {
			return true, nil
		}
	}
	return false, nil
}

func (m *Manager) ResolveRepoBrowserRef(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	ref RepoBrowserRef,
) (RepoBrowserRef, error) {
	_, sha, stale, err := m.resolveRepoBrowserRef(ctx, repo, ref)
	if err != nil {
		return RepoBrowserRef{}, err
	}
	resolved := ref
	resolved.SHA = sha
	resolved.Stale = stale
	if stale {
		resolved.RequestedSHA = strings.TrimSpace(ref.SHA)
	}
	return resolved, nil
}

const (
	repoBrowserCommitFormat       = "%H%x1f%an%x1f%ae%x1f%aI%x1f%s"
	repoBrowserCommitDetailFormat = "%H%x00%an%x00%ae%x00%aI%x00%s%x00%b"
	// The mark tells a commit from a path in NUL-separated output, where Git
	// separates the two differently for merges. No Git path starts with a slash.
	repoBrowserLastChangedCommitMark   = "/"
	repoBrowserLastChangedCommitFormat = "%x00" + repoBrowserLastChangedCommitMark + "%P%x1f" + repoBrowserCommitFormat
)

func parseRepoBrowserCommitLines(out []byte) ([]RepoBrowserCommit, error) {
	var commits []RepoBrowserCommit
	scanner := bufio.NewScanner(bytes.NewReader(out))
	scanner.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		commit, err := parseRepoBrowserCommitLine(line)
		if err != nil {
			return nil, err
		}
		commits = append(commits, commit)
	}
	return commits, scanner.Err()
}

func parseRepoBrowserCommitLine(line string) (RepoBrowserCommit, error) {
	parts := strings.SplitN(line, "\x1f", 5)
	if len(parts) != 5 {
		return RepoBrowserCommit{}, fmt.Errorf("unexpected repo browser commit line: %q", line)
	}
	authoredAt, err := time.Parse(time.RFC3339, parts[3])
	if err != nil {
		return RepoBrowserCommit{}, fmt.Errorf("parse repo browser commit time %q: %w", parts[3], err)
	}
	return RepoBrowserCommit{
		SHA:         parts[0],
		AuthorName:  truncateCommitText(parts[1], commitIdentityMaxBytes),
		AuthorEmail: truncateCommitText(parts[2], commitIdentityMaxBytes),
		AuthoredAt:  authoredAt.UTC(),
		Subject:     truncateCommitText(parts[4], commitMessageMaxBytes),
	}, nil
}

func parseRepoBrowserCommitDetail(out []byte) (RepoBrowserCommit, error) {
	raw := strings.TrimSuffix(string(out), "\n")
	if raw == "" {
		return RepoBrowserCommit{}, nil
	}
	parts := strings.SplitN(raw, "\x00", 6)
	if len(parts) != 6 {
		return RepoBrowserCommit{}, fmt.Errorf("unexpected repo browser commit detail: %q", raw)
	}
	authoredAt, err := time.Parse(time.RFC3339, parts[3])
	if err != nil {
		return RepoBrowserCommit{}, fmt.Errorf("parse repo browser commit time %q: %w", parts[3], err)
	}
	return RepoBrowserCommit{
		SHA:         parts[0],
		AuthorName:  truncateCommitText(parts[1], commitIdentityMaxBytes),
		AuthorEmail: truncateCommitText(parts[2], commitIdentityMaxBytes),
		AuthoredAt:  authoredAt.UTC(),
		Subject:     truncateCommitText(parts[4], commitMessageMaxBytes),
		Body:        truncateCommitText(strings.TrimSuffix(parts[5], "\n"), commitMessageMaxBytes),
	}, nil
}

func (m *Manager) resolveRepoBrowserRef(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	ref RepoBrowserRef,
) (dir string, sha string, stale bool, err error) {
	dir, err = m.repoBrowserClonePath(repo)
	if err != nil {
		return "", "", false, err
	}
	switch ref.Type {
	case RepoBrowserRefBranch:
		if strings.TrimSpace(ref.Name) == "" {
			return "", "", false, fmt.Errorf("%w: empty branch", ErrNotFound)
		}
		sha, err = m.resolveExactRefInDir(ctx, dir, remoteBranchRef(ref.Name))
	case RepoBrowserRefTag:
		if strings.TrimSpace(ref.Name) == "" {
			return "", "", false, fmt.Errorf("%w: empty tag", ErrNotFound)
		}
		sha, err = m.resolveExactRefInDir(ctx, dir, repoBrowserTagRefPrefix+ref.Name)
	case RepoBrowserRefCommit:
		if !IsFullHexSHA(ref.SHA) {
			return "", "", false, fmt.Errorf("%w: %s", ErrNotFound, ref.SHA)
		}
		sha, err = m.resolveRefInDir(ctx, dir, ref.SHA)
	default:
		err = fmt.Errorf("%w: unsupported ref type %q", ErrNotFound, ref.Type)
	}
	if err != nil {
		return "", "", false, err
	}
	return dir, sha, ref.SHA != "" && ref.SHA != sha, nil
}

func repoBrowserCloneContext(ctx context.Context, repo RepoBrowserRepoRef) context.Context {
	if !repo.Key.IsZero() {
		ctx = WithRepositoryIdentity(ctx, providerplatform.RepositoryIdentity{
			Provider:     repo.Provider,
			PlatformHost: repo.Host,
			Key:          repo.Key,
		})
	}
	if repo.RequireCredential {
		ctx = WithRequiredCredential(ctx)
	}
	return ctx
}

func repoBrowserRepoKey(repo RepoBrowserRepoRef) string {
	return strings.Join([]string{
		strings.ToLower(strings.TrimSpace(repo.Provider)),
		strings.ToLower(strings.TrimSpace(repo.Host)),
		strings.Trim(strings.TrimSpace(repo.RepoPath), "/"),
		repo.Key.String(),
	}, "\x00")
}

func (m *Manager) repoBrowserClonePath(repo RepoBrowserRepoRef) (string, error) {
	ctx := repoBrowserCloneContext(context.Background(), repo)
	return m.ClonePathForContext(ctx, repo.Provider, repo.Host, repo.Owner, repo.Name)
}

func (m *Manager) EnsureRepoBrowserClone(ctx context.Context, repo RepoBrowserRepoRef) error {
	if err := m.ensureRepoBrowserCloneLocal(ctx, repo); err != nil {
		return err
	}
	m.registerRepoBrowserRepo(repo)
	return nil
}

func (m *Manager) RefreshRepoBrowserClone(ctx context.Context, repo RepoBrowserRepoRef) error {
	return m.refreshRepoBrowserClone(ctx, repo, repoBrowserRefreshRespectCaller)
}

type repoBrowserRefreshWorkMode uint8

const (
	repoBrowserRefreshRespectCaller repoBrowserRefreshWorkMode = iota
	repoBrowserRefreshDetachCaller
)

func repoBrowserRefreshWorkParent(ctx context.Context, mode repoBrowserRefreshWorkMode) context.Context {
	if mode == repoBrowserRefreshDetachCaller {
		return context.WithoutCancel(ctx)
	}
	return ctx
}

func (m *Manager) refreshRepoBrowserClone(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	mode repoBrowserRefreshWorkMode,
) error {
	ctx = repoBrowserCloneContext(ctx, repo)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.validateRepoBrowserRemote(repo, repo.RemoteURL); err != nil {
		return err
	}
	namespace := cloneNamespaceForContext(ctx, repo.Provider)
	dir, err := m.ClonePathInNamespace(namespace, repo.Host, repo.Owner, repo.Name)
	if err != nil {
		return err
	}
	key := ensureCloneKey(namespace, repo.Host, repo.Owner, repo.Name)
	run := func() (any, error) {
		opCtx, cancel := context.WithTimeout(
			repoBrowserRefreshWorkParent(ctx, mode),
			ensureCloneTimeout,
		)
		defer cancel()
		m.ensureMu.Lock()
		_, active := m.ensureFlights[key]
		_, statErr := os.Stat(filepath.Join(dir, "HEAD"))
		m.ensureMu.Unlock()
		if active || os.IsNotExist(statErr) {
			if err := m.ensureRepoBrowserColdFlight(opCtx, repo, dir, key, mode); err != nil {
				return nil, err
			}
			// If we joined an in-flight general clone, fetch tags too so
			// scheduled refreshes always pick up new tags.
			if active {
				if err := m.validateRepoBrowserExistingOrigin(opCtx, repo, dir); err != nil {
					return nil, err
				}
				if err := m.fetchRepoBrowserTags(
					opCtx, repo.Provider, repo.Host, repo.Owner, repo.Name, dir,
				); err != nil {
					return nil, err
				}
			}
			if err := markRepoBrowserClone(dir); err != nil {
				return nil, err
			}
			return nil, nil
		}
		if statErr != nil {
			return nil, statErr
		}
		if err := m.validateRepoBrowserExistingOrigin(opCtx, repo, dir); err != nil {
			return nil, err
		}
		if err := m.ensureRefspecs(opCtx, dir); err != nil {
			return nil, err
		}
		shallow, err := isShallowClone(dir)
		if err != nil {
			return nil, err
		}
		if !shallow {
			current, err := m.repoBrowserRefsCurrent(opCtx, repo, dir)
			if err != nil {
				return nil, err
			}
			if current {
				return nil, markRepoBrowserClone(dir)
			}
		}
		if err := m.fetchRepoBrowserBranches(opCtx, repo, dir, shallow); err != nil {
			return nil, err
		}
		if shallow {
			m.markRepoBrowserUnshallowed(key)
		}
		if err := m.fetchRepoBrowserTags(
			opCtx, repo.Provider, repo.Host, repo.Owner, repo.Name, dir,
		); err != nil {
			return nil, err
		}
		if err := markRepoBrowserClone(dir); err != nil {
			return nil, err
		}
		return nil, nil
	}
	select {
	case res := <-m.repoBrowserRefreshSF.DoChan(key, run):
		if res.Err != nil {
			return res.Err
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	m.registerRepoBrowserRepo(repo)
	return nil
}

func (m *Manager) repoBrowserRefsCurrent(ctx context.Context, repo RepoBrowserRepoRef, dir string) (bool, error) {
	if err := m.validateConfiguredRemoteNetwork(ctx, repo.Provider, repo.Host, dir, "origin"); err != nil {
		return false, fmt.Errorf("git ls-remote repo browser refs: %w", err)
	}
	out, err := retryTransient(ctx, "git ls-remote repo browser refs", func() ([]byte, error) {
		return m.gitNetworked(ctx, m.readSourceForRepo(repo.Provider, repo.Host, repo.Owner, repo.Name),
			repo.Provider, repo.Host, dir, nil, "ls-remote", "--symref", "origin", "HEAD", "refs/heads/*", "refs/tags/*")
	})
	if err != nil {
		return false, fmt.Errorf("git ls-remote repo browser refs: %w", err)
	}
	local, err := m.snapshotCloneRefs(ctx, dir, "refs/remotes/origin", repoBrowserTagRefNamespace)
	if err != nil {
		return false, err
	}
	branches := make(map[string]string)
	var head string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(out), "\n"), "\n") {
		value, name, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		switch {
		case name == "HEAD" && strings.HasPrefix(value, "ref: refs/heads/"):
			head = "refs/remotes/origin/" + strings.TrimPrefix(value, "ref: refs/heads/")
		case strings.HasPrefix(name, "refs/heads/"):
			branches["refs/remotes/origin/"+strings.TrimPrefix(name, "refs/heads/")] = value
		case strings.HasPrefix(name, "refs/tags/") && !strings.HasSuffix(name, "^{}"):
			if local[repoBrowserTagRefPrefix+strings.TrimPrefix(name, "refs/tags/")].objectName != value {
				return false, nil
			}
		}
	}
	_, headAdvertised := branches[head]
	for name, state := range local {
		if strings.HasPrefix(name, "refs/remotes/origin/") && name != "refs/remotes/origin/HEAD" {
			if branches[name] != state.objectName {
				return false, nil
			}
			delete(branches, name)
		}
	}
	if headAdvertised && local["refs/remotes/origin/HEAD"].symref != head {
		return false, nil
	}
	return len(branches) == 0, nil
}

func (m *Manager) RefreshRepoBrowserClones(ctx context.Context) {
	for _, repo := range m.repoBrowserReposSnapshot() {
		if err := ctx.Err(); err != nil {
			return
		}
		if err := m.refreshRepoBrowserClone(ctx, repo, repoBrowserRefreshRespectCaller); err != nil {
			slog.Warn("repo browser clone refresh failed",
				"provider", repo.Provider,
				"host", repo.Host,
				"repo", repo.RepoPath,
				"err", err)
		}
	}
}

func (m *Manager) RegisterExistingRepoBrowserClone(ctx context.Context, repo RepoBrowserRepoRef) (bool, error) {
	ctx = repoBrowserCloneContext(ctx, repo)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := m.validateRepoBrowserRemote(repo, repo.RemoteURL); err != nil {
		return false, err
	}
	dir, err := m.repoBrowserClonePath(repo)
	if err != nil {
		return false, err
	}
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if _, err := os.Stat(filepath.Join(dir, repoBrowserMarkerFile)); os.IsNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if err := m.validateRepoBrowserExistingOrigin(ctx, repo, dir); err != nil {
		return false, err
	}
	if err := m.ensureRefspecs(ctx, dir); err != nil {
		return false, err
	}
	m.registerRepoBrowserRepo(repo)
	return true, nil
}

func (m *Manager) ensureRepoBrowserCloneLocal(ctx context.Context, repo RepoBrowserRepoRef) error {
	ctx = repoBrowserCloneContext(ctx, repo)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.validateRepoBrowserRemote(repo, repo.RemoteURL); err != nil {
		return err
	}
	namespace := cloneNamespaceForContext(ctx, repo.Provider)
	dir, err := m.ClonePathInNamespace(namespace, repo.Host, repo.Owner, repo.Name)
	if err != nil {
		return err
	}
	key := ensureCloneKey(namespace, repo.Host, repo.Owner, repo.Name)

	m.ensureMu.Lock()
	_, active := m.ensureFlights[key]
	_, statErr := os.Stat(filepath.Join(dir, "HEAD"))
	m.ensureMu.Unlock()

	if !active && statErr == nil {
		if err := m.validateRepoBrowserExistingOrigin(ctx, repo, dir); err != nil {
			return err
		}
		if err := m.ensureRefspecs(ctx, dir); err != nil {
			return err
		}
		if err := m.ensureRepoBrowserOriginRefs(ctx, dir); err != nil {
			return err
		}
		if err := m.ensureRepoBrowserUnshallowed(ctx, repo, dir, key); err != nil {
			return err
		}
		return markRepoBrowserClone(dir)
	}
	if !active && !os.IsNotExist(statErr) {
		return statErr
	}
	if err := m.ensureRepoBrowserColdFlight(ctx, repo, dir, key, repoBrowserRefreshDetachCaller); err != nil {
		return err
	}
	if err := m.validateRepoBrowserExistingOrigin(ctx, repo, dir); err != nil {
		return err
	}
	if err := m.ensureRepoBrowserOriginRefs(ctx, dir); err != nil {
		return err
	}
	if err := m.ensureRepoBrowserUnshallowed(ctx, repo, dir, key); err != nil {
		return err
	}
	return markRepoBrowserClone(dir)
}

func (m *Manager) ensureRepoBrowserColdFlight(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	dir, key string,
	mode repoBrowserRefreshWorkMode,
) error {
	run := func() error {
		opCtx, cancel := context.WithTimeout(
			repoBrowserRefreshWorkParent(ctx, mode),
			ensureCloneTimeout,
		)
		defer cancel()
		if _, err := os.Stat(filepath.Join(dir, "HEAD")); err == nil {
			if err := m.validateRepoBrowserExistingOrigin(opCtx, repo, dir); err != nil {
				return err
			}
			return m.ensureRefspecs(opCtx, dir)
		} else if !os.IsNotExist(err) {
			return err
		}
		return m.cloneRepoBrowserCold(opCtx, repo, dir)
	}
	_, _, err := m.awaitEnsureCloneFlight(ctx, key, run, nil, true)
	return err
}

func (m *Manager) cloneRepoBrowserCold(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	clonePath string,
) error {
	if err := os.MkdirAll(filepath.Dir(clonePath), 0o755); err != nil {
		return fmt.Errorf("mkdir for repo browser clone: %w", err)
	}
	templateDir, err := userTemplateDir(ctx)
	if err != nil {
		return err
	}
	slog.Info("cloning bare repo", "path", clonePath)
	_, err = retryTransient(ctx, "git clone --bare", func() ([]byte, error) {
		if err := os.RemoveAll(clonePath); err != nil {
			return nil, fmt.Errorf("cleanup partial clone: %w", err)
		}
		return m.gitCloneBare(
			ctx, repo.Provider, repo.Host, repo.Owner, repo.Name,
			clonePath, repo.RemoteURL, templateDir,
		)
	})
	if err != nil {
		return fmt.Errorf("git clone --bare: %w", err)
	}

	// Install the standard managed refspecs so later sync or workspace fetches
	// populate refs/pull/*/head on demand, while materializing origin tracking
	// refs locally so the initial browser open avoids a second networked fetch.
	for _, refspec := range m.configuredRefspecs() {
		if _, err := m.git(ctx, clonePath,
			"config", "--add", "remote.origin.fetch", refspec); err != nil {
			_ = os.RemoveAll(clonePath)
			return fmt.Errorf("add fetch refspec %q: %w", refspec, err)
		}
	}
	if err := m.materializeRepoBrowserOriginRefs(ctx, clonePath); err != nil {
		_ = os.RemoveAll(clonePath)
		return err
	}
	return nil
}

func (m *Manager) ensureRepoBrowserOriginRefs(ctx context.Context, dir string) error {
	hasOrigin, err := m.hasRepoBrowserOriginRefs(ctx, dir)
	if err != nil {
		return err
	}
	hasOriginHead := false
	if hasOrigin {
		if _, err := m.git(ctx, dir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err == nil {
			hasOriginHead = true
		}
	}
	needsTags, err := m.needsRepoBrowserTagMaterialization(ctx, dir)
	if err != nil {
		return err
	}
	if hasOrigin && hasOriginHead && !needsTags {
		return nil
	}
	_, err = withCloneWorktreeLock(ctx, dir, func() ([]byte, error) {
		hasOrigin, err := m.hasRepoBrowserOriginRefs(ctx, dir)
		if err != nil {
			return nil, err
		}
		if !hasOrigin {
			if err := m.materializeRepoBrowserOriginRefs(ctx, dir); err != nil {
				return nil, err
			}
			return nil, nil
		}
		if _, err := m.git(ctx, dir, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err != nil {
			if err := m.materializeRepoBrowserOriginHead(ctx, dir); err != nil {
				return nil, err
			}
		}
		needsTags, err := m.needsRepoBrowserTagMaterialization(ctx, dir)
		if err != nil {
			return nil, err
		}
		if needsTags {
			if err := m.materializeRepoBrowserTags(ctx, dir); err != nil {
				return nil, err
			}
		}
		return nil, nil
	})
	return err
}

func (m *Manager) hasRepoBrowserOriginRefs(ctx context.Context, dir string) (bool, error) {
	return m.hasRefsUnder(ctx, dir, "refs/remotes/origin", "refs/remotes/origin/HEAD")
}

func (m *Manager) needsRepoBrowserTagMaterialization(ctx context.Context, dir string) (bool, error) {
	hasBrowserTags, err := m.hasRefsUnder(ctx, dir, repoBrowserTagRefNamespace)
	if err != nil || hasBrowserTags {
		return false, err
	}
	return m.hasRefsUnder(ctx, dir, "refs/tags")
}

func (m *Manager) hasRefsUnder(
	ctx context.Context,
	dir string,
	prefix string,
	excludes ...string,
) (bool, error) {
	// Avoid --exclude (Git 2.42+) by fetching up to len(excludes)+1 refs and
	// filtering excluded ref names in Go.
	out, err := m.git(
		ctx, dir,
		"for-each-ref",
		"--count="+strconv.Itoa(len(excludes)+1),
		"--format=%(refname)",
		prefix,
	)
	if err != nil {
		return false, fmt.Errorf("check repo browser refs under %s: %w", prefix, err)
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		name := strings.TrimSpace(line)
		if name == "" || slices.Contains(excludes, name) {
			continue
		}
		return true, nil
	}
	return false, nil
}

func (m *Manager) materializeRepoBrowserOriginRefs(ctx context.Context, dir string) error {
	out, err := m.git(ctx, dir, "for-each-ref", "--format=%(refname)%00%(objectname)", "refs/heads")
	if err != nil {
		return fmt.Errorf("list repo browser cloned branches: %w", err)
	}
	var stdin bytes.Buffer
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == "" {
			continue
		}
		refName, sha, ok := strings.Cut(line, "\x00")
		if !ok || sha == "" {
			continue
		}
		branch, ok := strings.CutPrefix(refName, "refs/heads/")
		if !ok || branch == "" {
			continue
		}
		stdin.WriteString("update ")
		stdin.WriteString(remoteBranchRef(branch))
		stdin.WriteByte(0)
		stdin.WriteString(sha)
		stdin.WriteString("\x00\x00")
	}
	if stdin.Len() > 0 {
		if _, err := m.gitWithInput(ctx, dir, stdin.Bytes(), "update-ref", "-z", "--stdin"); err != nil {
			return fmt.Errorf("materialize repo browser origin refs: %w", err)
		}
	}
	if err := m.materializeRepoBrowserOriginHead(ctx, dir); err != nil {
		return err
	}
	return m.materializeRepoBrowserTags(ctx, dir)
}

func (m *Manager) materializeRepoBrowserTags(ctx context.Context, dir string) error {
	out, err := m.git(ctx, dir, "for-each-ref", "--format=%(refname)%00%(objectname)", "refs/tags")
	if err != nil {
		return fmt.Errorf("list repo browser cloned tags: %w", err)
	}
	var stdin bytes.Buffer
	for line := range strings.SplitSeq(string(out), "\n") {
		if line == "" {
			continue
		}
		refName, sha, ok := strings.Cut(line, "\x00")
		if !ok || sha == "" {
			continue
		}
		tag, ok := strings.CutPrefix(refName, "refs/tags/")
		if !ok || tag == "" {
			continue
		}
		stdin.WriteString("update ")
		stdin.WriteString(repoBrowserTagRefPrefix + tag)
		stdin.WriteByte(0)
		stdin.WriteString(sha)
		stdin.WriteString("\x00\x00")
	}
	if stdin.Len() > 0 {
		if _, err := m.gitWithInput(ctx, dir, stdin.Bytes(), "update-ref", "-z", "--stdin"); err != nil {
			return fmt.Errorf("materialize repo browser tags: %w", err)
		}
	}
	return nil
}

func (m *Manager) materializeRepoBrowserOriginHead(ctx context.Context, dir string) error {
	headOut, err := m.git(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		if code, ok := gitExitCode(err); ok && code == 1 {
			return nil
		}
		return fmt.Errorf("read HEAD for repo browser origin HEAD: %w", err)
	}
	headRef := strings.TrimSpace(string(headOut))
	branch, ok := strings.CutPrefix(headRef, "refs/heads/")
	if !ok || branch == "" {
		return nil
	}
	target := remoteBranchRef(branch)
	if _, err := m.git(ctx, dir, "show-ref", "--verify", "--quiet", target); err != nil {
		if isShowRefMissingError(err) {
			return nil
		}
		return fmt.Errorf("verify repo browser origin HEAD target %s: %w", target, err)
	}
	if _, err := m.git(ctx, dir, "symbolic-ref", "refs/remotes/origin/HEAD", target); err != nil {
		return fmt.Errorf("set repo browser origin HEAD: %w", err)
	}
	return nil
}

func (m *Manager) ensureRepoBrowserUnshallowed(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	dir, key string,
) error {
	shallow, err := isShallowClone(dir)
	if err != nil || !shallow {
		return err
	}
	if m.repoBrowserAlreadyUnshallowed(key) {
		return nil
	}
	run := func() (any, error) {
		opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ensureCloneTimeout)
		defer cancel()
		stillShallow, err := isShallowClone(dir)
		if err != nil || !stillShallow {
			return nil, err
		}
		if err := m.fetchRepoBrowserBranches(opCtx, repo, dir, true); err != nil {
			return nil, err
		}
		m.markRepoBrowserUnshallowed(key)
		return nil, nil
	}
	select {
	case res := <-m.repoBrowserRefreshSF.DoChan("unshallow\x00"+key, run):
		return res.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) repoBrowserAlreadyUnshallowed(key string) bool {
	m.repoBrowserMu.Lock()
	defer m.repoBrowserMu.Unlock()
	_, ok := m.repoBrowserUnshallowed[key]
	return ok
}

func (m *Manager) markRepoBrowserUnshallowed(key string) {
	m.repoBrowserMu.Lock()
	defer m.repoBrowserMu.Unlock()
	if m.repoBrowserUnshallowed == nil {
		m.repoBrowserUnshallowed = make(map[string]struct{})
	}
	m.repoBrowserUnshallowed[key] = struct{}{}
}

func isShallowClone(dir string) (bool, error) {
	_, err := os.Stat(filepath.Join(dir, "shallow"))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func markRepoBrowserClone(dir string) error {
	markerPath := filepath.Join(dir, repoBrowserMarkerFile)
	if _, err := os.Stat(markerPath); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.WriteFile(markerPath, nil, 0o600); err != nil {
		return fmt.Errorf("mark repo browser clone: %w", err)
	}
	return nil
}

func (m *Manager) validateRepoBrowserExistingOrigin(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	dir string,
) error {
	if out, err := m.git(ctx, dir, "config", "--get", "remote.origin.url"); err == nil {
		if err := m.validateRepoBrowserRemote(repo, strings.TrimSpace(string(out))); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) fetchRepoBrowserBranches(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	clonePath string,
	unshallow bool,
) error {
	if err := m.validateConfiguredRemoteNetwork(ctx, repo.Provider, repo.Host, clonePath, "origin"); err != nil {
		return fmt.Errorf("git fetch repo browser branches: %w", err)
	}
	args := []string{"fetch", "--prune", "--no-tags"}
	if unshallow {
		args = append(args, "--unshallow")
	}
	args = append(args, "origin", remoteTrackingRefspec)
	_, err := retryTransient(ctx, "git fetch repo browser branches", func() ([]byte, error) {
		return withFetchLock(ctx, clonePath, func(ctx context.Context) ([]byte, error) {
			return m.gitNetworked(
				ctx, m.readSourceForRepo(repo.Provider, repo.Host, repo.Owner, repo.Name),
				repo.Provider, repo.Host, clonePath, nil, args...,
			)
		})
	})
	if err != nil {
		return fmt.Errorf("git fetch repo browser branches: %w", err)
	}
	if empty, err := m.emptyCloneInDir(ctx, clonePath); err == nil && empty {
		return nil
	}
	_, setHeadErr := retryTransient(ctx, "git remote set-head", func() ([]byte, error) {
		return m.gitNetworked(
			ctx, m.readSourceForRepo(repo.Provider, repo.Host, repo.Owner, repo.Name),
			repo.Provider, repo.Host, clonePath, nil,
			"remote", "set-head", "origin", "-a",
		)
	})
	if setHeadErr != nil {
		slog.Warn("failed to repair origin HEAD",
			"path", clonePath, "err", setHeadErr)
	}
	m.maybeRunMaintenance(ctx, clonePath)
	return nil
}

func (m *Manager) registerRepoBrowserRepo(repo RepoBrowserRepoRef) {
	m.repoBrowserMu.Lock()
	defer m.repoBrowserMu.Unlock()
	m.repoBrowserRepos[repoBrowserRepoKey(repo)] = repo
}

func (m *Manager) repoBrowserReposSnapshot() []RepoBrowserRepoRef {
	m.repoBrowserMu.Lock()
	defer m.repoBrowserMu.Unlock()
	repos := make([]RepoBrowserRepoRef, 0, len(m.repoBrowserRepos))
	for _, repo := range m.repoBrowserRepos {
		repos = append(repos, repo)
	}
	return repos
}

func (m *Manager) fetchRepoBrowserTags(
	ctx context.Context, platform, host, owner, name, clonePath string,
) error {
	// Repo browser refs need current remote tag targets without touching local
	// workspace tags under refs/tags/*, and general clone refreshes deliberately
	// fetch with --no-tags so sync/diff hot paths stay decoupled from tags.
	_, err := retryTransient(ctx, "git fetch repo browser tags", func() ([]byte, error) {
		return withFetchLock(ctx, clonePath, func(ctx context.Context) ([]byte, error) {
			return m.gitNetworked(
				ctx, m.readSourceForRepo(platform, host, owner, name), platform, host, clonePath, nil,
				"fetch", "--no-tags", "origin", repoBrowserTagRefspec,
			)
		})
	})
	if err != nil {
		return fmt.Errorf("git fetch repo browser tags: %w", err)
	}
	return nil
}

func (m *Manager) validateRepoBrowserRemote(repo RepoBrowserRepoRef, remoteURL string) error {
	if err := validateRemoteURLIdentity(repo.Provider, repo.Host, repo.Owner, repo.Name, remoteURL); err != nil {
		return err
	}
	return m.validateRemoteTransport(repo.Provider, repo.Host, remoteURL)
}

func (m *Manager) resolveRepoBrowserDefaultBranch(
	ctx context.Context,
	repo RepoBrowserRepoRef,
	preferred string,
) (branch string, ref string, err error) {
	dir, err := m.repoBrowserClonePath(repo)
	if err != nil {
		return "", "", err
	}

	preferred = strings.TrimSpace(preferred)
	if preferred != "" {
		for _, candidate := range branchActivityRefCandidates(preferred) {
			if sha, err := m.resolveExactRefInDir(ctx, dir, candidate); err == nil {
				return defaultBranchNameForResolvedCandidate(preferred, candidate), sha, nil
			} else if !isMissingRefError(err) {
				return "", "", fmt.Errorf("resolve preferred default branch %s: %w", preferred, err)
			}
		}
	}

	out, err := m.git(ctx, dir,
		"symbolic-ref", "--quiet", "refs/remotes/origin/HEAD",
	)
	if err != nil {
		return "", "", fmt.Errorf("resolve origin HEAD: %w", err)
	}
	remoteRef := strings.TrimSpace(string(out))
	branch, ok := strings.CutPrefix(remoteRef, "refs/remotes/origin/")
	if !ok || branch == "" || branch == "HEAD" {
		return "", "", fmt.Errorf("resolve origin HEAD: %w", ErrNotFound)
	}
	sha, err := m.resolveExactRefInDir(ctx, dir, remoteRef)
	if err != nil {
		return "", "", fmt.Errorf("resolve origin HEAD target %s: %w", remoteRef, err)
	}
	return branch, sha, nil
}

func (m *Manager) resolveExactRefInDir(
	ctx context.Context,
	dir string,
	ref string,
) (string, error) {
	out, err := m.git(ctx, dir,
		"show-ref", "--verify", "--hash", ref,
	)
	if err != nil {
		if isShowRefMissingError(err) {
			return "", fmt.Errorf("%w: %w", ErrNotFound, err)
		}
		return "", err
	}
	objectID := strings.TrimSpace(string(out))
	if objectID == "" {
		return "", fmt.Errorf("%w: %s", ErrNotFound, ref)
	}
	return m.resolveRefInDir(ctx, dir, objectID)
}

func isShowRefMissingError(err error) bool {
	if errors.Is(err, ErrNotFound) {
		return true
	}
	if strings.Contains(strings.ToLower(err.Error()), "not a valid ref") {
		return true
	}
	type exitCoder interface {
		error
		ExitCode() (int, bool)
	}
	if exitErr, ok := errors.AsType[exitCoder](err); ok {
		code, ok := exitErr.ExitCode()
		return ok && code == 1
	}
	return false
}

func cleanRepoBrowserPath(pathName string) (string, error) {
	if pathName == "" || strings.ContainsRune(pathName, 0) || path.IsAbs(pathName) {
		return "", ErrUnsafePath
	}
	cleaned := path.Clean(strings.ReplaceAll(pathName, "\\", "/"))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", ErrUnsafePath
	}
	return cleaned, nil
}

func literalRepoBrowserPathspec(pathName string) string {
	return ":(literal)" + pathName
}

func mediaTypeForRepoBrowserPath(pathName string) string {
	ext := strings.ToLower(filepath.Ext(pathName))
	if ext == ".svg" {
		return "image/svg+xml"
	}
	if typ := mime.TypeByExtension(ext); typ != "" {
		return typ
	}
	return ""
}

func repoBrowserAssetMediaTypeAllowed(mediaType string) bool {
	typ, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		typ = mediaType
	}
	switch strings.ToLower(strings.TrimSpace(typ)) {
	case "image/avif", "image/bmp", "image/gif", "image/jpeg", "image/png", "image/webp":
		return true
	default:
		return false
	}
}

// IsFullHexSHA reports whether sha is a full object ID: 40 hex characters
// for SHA-1 repositories or 64 for SHA-256 repositories.
func IsFullHexSHA(sha string) bool {
	if len(sha) != 40 && len(sha) != 64 {
		return false
	}
	for _, r := range sha {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			continue
		}
		return false
	}
	return true
}
