package routepolicy

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.kenn.io/forge/internal/pathidentity"
	"go.kenn.io/forge/internal/server/httpapi"
)

type filesystemCompleteInput struct {
	// Path is the partial path being typed. A trailing slash lists the
	// directory's children; otherwise the last component is a prefix
	// filter against its parent's children.
	Path string `query:"path" required:"true"`
}

type filesystemCompleteOutput struct {
	Body struct {
		Completions []string `json:"completions"`
	}
}

type filesystemValidateRepoInput struct {
	Path string `query:"path" required:"true"`
}

type filesystemValidateRepoOutput struct {
	Body struct {
		IsValid bool `json:"is_valid"`
		// RootPath is the repository root when valid: a subdirectory
		// inside a checkout resolves to its toplevel so it cannot
		// register as its own project; bare repositories resolve to
		// the path itself.
		RootPath string `json:"root_path,omitempty"`
		Message  string `json:"message,omitempty"`
	}
}

type localRepository struct {
	Name      string `json:"name"`
	LocalPath string `json:"local_path"`
	Added     bool   `json:"added"`
}

type filesystemRepositoriesOutput struct {
	Body struct {
		Repositories []localRepository `json:"repositories"`
	}
}

func (s *Handlers) ListFilesystemRepositories(ctx context.Context, _ *struct{}) (*filesystemRepositoriesOutput, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, httpapi.Internal("resolve home directory: " + err.Error())
	}
	projects, err := s.Db.ListProjects(ctx)
	if err != nil {
		return nil, httpapi.Internal("list projects: " + err.Error())
	}
	registered := make(map[string]bool)
	for _, project := range projects {
		path, err := pathidentity.CanonicalExisting(project.LocalPath)
		if err != nil {
			path = filepath.Clean(project.LocalPath)
		}
		registered[path] = true
	}
	seen := make(map[string]bool)
	out := &filesystemRepositoriesOutput{}
	out.Body.Repositories = []localRepository{}
	for _, folder := range []string{"code", "src", "projects", "dev", "repos", "git", "Developer"} {
		dir := filepath.Join(home, folder)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !completionEntryIsDir(dir, entry) {
				continue
			}
			path, err := pathidentity.CanonicalExisting(filepath.Join(dir, entry.Name()))
			if err != nil || seen[path] {
				continue
			}
			if _, err := os.Stat(filepath.Join(path, ".git")); err != nil {
				output, err := gitDiscoveryOutput(ctx, path, "rev-parse", "--is-bare-repository", "--absolute-git-dir")
				bare, gitDir, ok := strings.Cut(output, "\n")
				if err != nil || !ok || bare != "true" {
					continue
				}
				root, err := pathidentity.CanonicalExisting(filepath.FromSlash(strings.TrimSuffix(gitDir, "\n")))
				if err != nil || root != path {
					continue
				}
			}
			seen[path] = true
			out.Body.Repositories = append(out.Body.Repositories, localRepository{Name: entry.Name(), LocalPath: path, Added: registered[path]})
		}
	}
	sort.Slice(out.Body.Repositories, func(i, j int) bool { return out.Body.Repositories[i].LocalPath < out.Body.Repositories[j].LocalPath })
	return out, nil
}

func (s *Handlers) CompleteFilesystemPath(
	_ context.Context, input *filesystemCompleteInput,
) (*filesystemCompleteOutput, error) {
	partial := input.Path

	var searchDir string
	var namePrefix string
	if before, ok := strings.CutSuffix(partial, "/"); ok {
		searchDir = before
		if searchDir == "" {
			searchDir = "/"
		}
	} else {
		searchDir = filepath.Dir(partial)
		namePrefix = filepath.Base(partial)
	}

	out := &filesystemCompleteOutput{}
	out.Body.Completions = []string{}
	entries, err := os.ReadDir(searchDir)
	if err != nil {
		// Nonexistent or unreadable prefixes complete to nothing; the
		// caller is mid-keystroke, not asserting the path exists.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) ||
			errors.Is(err, os.ErrInvalid) {
			return out, nil
		}
		return nil, httpapi.Internal("read directory: " + err.Error())
	}
	for _, entry := range entries {
		if !completionEntryIsDir(searchDir, entry) {
			continue
		}
		if namePrefix != "" && !strings.HasPrefix(entry.Name(), namePrefix) {
			continue
		}
		out.Body.Completions = append(
			out.Body.Completions,
			filepath.Join(searchDir, entry.Name())+"/",
		)
	}
	return out, nil
}

// completionEntryIsDir reports whether a directory entry completes as
// a directory. DirEntry.IsDir does not follow symlinks, so symlinked
// checkout locations resolve through os.Stat — validation would accept
// them, and the browser should offer them.
func completionEntryIsDir(searchDir string, entry os.DirEntry) bool {
	if entry.IsDir() {
		return true
	}
	if entry.Type()&os.ModeSymlink == 0 {
		return false
	}
	info, err := os.Stat(filepath.Join(searchDir, entry.Name()))
	if err != nil {
		return false
	}
	return info.IsDir()
}

func filesystemPathIsGitDir(ctx context.Context, path string) bool {
	_, err := gitDiscoveryOutput(ctx, path, "rev-parse", "--git-dir")
	return err == nil
}

func (s *Handlers) ValidateFilesystemRepo(
	ctx context.Context, input *filesystemValidateRepoInput,
) (*filesystemValidateRepoOutput, error) {
	path := filepath.Clean(input.Path)
	out := &filesystemValidateRepoOutput{}

	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			out.Body.Message = "Directory not found"
			return out, nil
		}
		return nil, httpapi.Internal("stat path: " + err.Error())
	}
	if !info.IsDir() {
		out.Body.Message = "Directory not found"
		return out, nil
	}

	if !filesystemPathIsGitDir(ctx, path) {
		out.Body.Message = "Not a git repository"
		return out, nil
	}

	// Resolve to the repository root. Bare repositories have no
	// toplevel — the path itself is the root. Strip exactly the single
	// trailing newline git appends: a directory name ending in newline
	// characters is unusual but valid, and a broader trim would eat
	// those path characters.
	root := path
	if toplevel, err := gitDiscoveryOutput(
		ctx, path, "rev-parse", "--show-toplevel",
	); err == nil {
		if resolved := strings.TrimSuffix(toplevel, "\n"); resolved != "" {
			root = resolved
		}
	}

	out.Body.IsValid = true
	out.Body.RootPath = root
	return out, nil
}
