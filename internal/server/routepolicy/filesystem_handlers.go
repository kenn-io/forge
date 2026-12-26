package routepolicy

import (
	"cmp"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"

	"go.kenn.io/kit/fsname"
	gitcmd "go.kenn.io/kit/git/cmd"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/gitlayout"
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
		HomeDir      string            `json:"home_dir"`
		Repositories []localRepository `json:"repositories"`
		SearchedDirs []string          `json:"searched_dirs"`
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
	seen := make(map[string]int)
	out := &filesystemRepositoriesOutput{}
	out.Body.HomeDir = home
	out.Body.Repositories = []localRepository{}
	for _, project := range projects {
		if project.IsStale {
			continue
		}
		path, err := pathidentity.CanonicalExisting(repositoryMainCheckout(project.LocalPath))
		if err != nil {
			path = filepath.Clean(project.LocalPath)
		}
		if _, ok := seen[path]; !ok {
			seen[path] = len(out.Body.Repositories)
			out.Body.Repositories = append(out.Body.Repositories, localRepository{Name: project.DisplayName, LocalPath: project.LocalPath, Added: true})
		}
	}
	for _, folder := range []string{
		"code", "src", "projects", "dev", "repos", "git", "Developer",
		"Documents/GitHub", "OneDrive/Documents/GitHub", "source/repos",
		"worktrees", "workspace", "Workspace", "Projects", "Code", "IdeaProjects",
		"PycharmProjects", "WebstormProjects", "GolandProjects", "AndroidStudioProjects",
		"conductor/workspaces", ".codex/worktrees", ".cursor/worktrees", ".t3/worktrees",
	} {
		dir := filepath.Join(home, folder)
		out.Body.SearchedDirs = append(out.Body.SearchedDirs, dir)
		for _, child := range childDirs(dir) {
			if isRepositoryDir(child) {
				addFilesystemRepository(&out.Body.Repositories, seen, child)
				continue
			}
			// One level deeper finds owner folders such as code/org/name.
			// Skip hidden folders inside each search root.
			if strings.HasPrefix(filepath.Base(child), ".") {
				continue
			}
			for _, nested := range childDirs(child) {
				if isRepositoryDir(nested) {
					addFilesystemRepository(&out.Body.Repositories, seen, nested)
				}
			}
		}
	}
	sort.Slice(out.Body.Repositories, func(i, j int) bool { return out.Body.Repositories[i].LocalPath < out.Body.Repositories[j].LocalPath })
	return out, nil
}

func addFilesystemRepository(repositories *[]localRepository, seen map[string]int, dir string) {
	dir = repositoryMainCheckout(dir)
	path, err := pathidentity.CanonicalExisting(dir)
	if err != nil {
		return
	}
	if _, ok := seen[path]; ok {
		return
	}
	seen[path] = len(*repositories)
	*repositories = append(*repositories, localRepository{Name: filepath.Base(dir), LocalPath: path})
}

// repositoryMainCheckout maps a linked worktree to its main checkout or bare repository.
func repositoryMainCheckout(path string) string {
	resolved, _ := pathidentity.CanonicalExisting(path) // a symlink would misplace a relative gitdir
	dirs, err := gitlayout.Resolve(cmp.Or(resolved, path))
	if err != nil || filepath.Dir(dirs.GitDir) != filepath.Join(dirs.CommonDir, "worktrees") {
		return path
	}
	return strings.TrimSuffix(dirs.CommonDir, string(filepath.Separator)+".git")
}

// childDirs lists the directories directly inside dir, including
// symlinked ones. A missing or unreadable dir has none.
func childDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var dirs []string
	for _, entry := range entries {
		if completionEntryIsDir(dir, entry) {
			dirs = append(dirs, filepath.Join(dir, entry.Name()))
		}
	}
	return dirs
}

// isRepositoryDir reports whether path is a working checkout or a bare
// repository. It only stats files so the setup scan stays cheap.
func isRepositoryDir(path string) bool {
	if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
		return true
	}
	head, err := os.Stat(filepath.Join(path, "HEAD"))
	if err != nil || head.IsDir() {
		return false
	}
	for _, name := range []string{"objects", "refs"} {
		info, err := os.Stat(filepath.Join(path, name))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	return true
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

func (s *Handlers) ValidateFilesystemRepo(
	ctx context.Context, input *filesystemValidateRepoInput,
) (*filesystemValidateRepoOutput, error) {
	out := &filesystemValidateRepoOutput{}
	path := fsname.UnquoteWindowsPath(input.Path)
	if path == "" {
		// Clean would turn an empty path into the daemon's own directory.
		out.Body.Message = "Directory not found"
		return out, nil
	}
	path, err := config.ExpandTilde(filepath.ToSlash(path))
	if err != nil {
		return nil, httpapi.Internal("expand path: " + err.Error())
	}
	path = filepath.Clean(path)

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

	if _, err := gitDiscoveryOutput(ctx, path, "rev-parse", "--git-dir"); err != nil {
		out.Body.Message = "Not a git repository"
		if gitUnavailable(ctx, err) {
			out.Body.Message = gitUnavailableMessage(runtime.GOOS)
		}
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

func gitUnavailable(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOEXEC) {
		return true
	}
	if _, isGitErr := errors.AsType[*gitcmd.GitError](err); isGitErr {
		_, probeErr := gitDiscoveryOutput(ctx, "", "--version")
		return probeErr != nil && ctx.Err() == nil
	}
	return false
}

func gitUnavailableMessage(goos string) string {
	if goos == "darwin" {
		return "Git can't run. Install Git or run xcode-select --install in Terminal, then try again. If Git is already installed, restart Forge so it can find it."
	}
	return "Git can't run. Install Git, then try again. If Git is already installed, restart Forge so it can find it."
}
