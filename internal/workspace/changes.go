package workspace

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/gitclone"
	"go.kenn.io/forge/internal/procutil"
)

// ChangeObservation is a live, names-only read. An empty list is evidence
// of a clean checkout. An absent list means Git could not answer.
type ChangeObservation struct {
	ObservedAt     time.Time `json:"observed_at"`
	Head           string    `json:"head,omitempty"`
	Branch         string    `json:"branch,omitempty" doc:"Current local branch. Omitted for detached HEAD or unavailable observations."`
	Paths          *[]string `json:"paths,omitzero" doc:"Staged, unstaged and untracked names, excluding ignored files and submodules."`
	Reason         string    `json:"reason,omitempty"`
	Base           string    `json:"base,omitempty"`
	CommittedPaths *[]string `json:"committed_paths,omitzero" doc:"Paths differing between the requested ancestor and observed HEAD."`
	BaseReason     string    `json:"base_reason,omitempty"`
}

// ObserveChanges bypasses the diff cache and never refreshes the index,
// downloads missing objects or asks the workspace runtime for input.
func (m *Manager) ObserveChanges(ctx context.Context, ws Workspace, base string) (ChangeObservation, error) {
	unavailable := ChangeObservation{ObservedAt: time.Now().UTC(), Reason: "unavailable"}
	dir, repoID, projectID := ws.WorktreePath, ws.RepoID, ws.ProjectID
	if err := m.verifyWorkspaceRepository(ctx, &ws); err != nil || ws.WorktreePath != dir || ws.RepoID != repoID || ws.ProjectID != projectID || dir == "" {
		return unavailable, ctx.Err()
	}
	if ws.Status != "ready" {
		unavailable.Reason = "not_ready"
		return unavailable, ctx.Err()
	}
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return unavailable, ctx.Err()
	}
	if !ws.ExternalWorktree {
		_, commonDir, err := resolveWorktreeGitDirs(dir)
		if err != nil {
			return unavailable, ctx.Err()
		}
		state, err := m.observeWorkspaceRegistration(ctx, commonDir, dir)
		if err != nil || !state.Live || ws.ID == "" || state.Identity != ws.ID {
			return unavailable, ctx.Err()
		}
	}
	flags := []string{"--no-optional-locks", "-c", "core.fsmonitor=false", "-c", "submodule.recurse=false"}
	run := func(args ...string) (string, error) {
		cmd := workspaceGitCommand(ctx, dir, append(flags, args...)...)
		cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1")
		var warnings bytes.Buffer
		cmd.Stderr = &warnings
		out, err := procutil.Output(ctx, cmd, "git subprocess capacity")
		// Git can exit successfully after skipping an unreadable directory.
		if warnings.Len() > 0 && err == nil {
			return "", errors.New("incomplete workspace observation")
		}
		return string(out), err
	}
	// An abandoned directory inside another repository must not inherit it.
	if prefix, err := run("rev-parse", "--is-inside-work-tree", "--show-prefix"); err != nil || prefix != "true\n\n" {
		return unavailable, ctx.Err()
	}
	// Even status can execute repository-configured clean/process filters.
	names, err := run("config", "--null", "--name-only", "--list")
	if err != nil {
		return unavailable, ctx.Err()
	}
	partial := false
	for name := range strings.SplitSeq(names, "\x00") {
		if name == "extensions.partialclone" || (strings.HasPrefix(name, "remote.") && strings.HasSuffix(name, ".promisor")) {
			partial = true
		}
		if strings.HasPrefix(name, "filter.") && (strings.HasSuffix(name, ".clean") || strings.HasSuffix(name, ".process")) {
			return unavailable, ctx.Err()
		}
	}
	// Older Git lacks --no-lazy-fetch. Only a promisor repository can
	// fetch missing objects, so require support there and fail closed.
	if partial {
		flags = append(flags, "--no-lazy-fetch")
	}
	// Adopted PR checkouts have no Forge marker. Require the persisted
	// head object to still be present, without assuming it remains HEAD.
	if ws.ExternalWorktree && ws.RepoID != 0 {
		if m.db == nil {
			return unavailable, ctx.Err()
		}
		spec, err := m.db.GetWorkspaceLaunchSpec(ctx, ws.ID)
		if err != nil || spec == nil || spec.Pull == nil || !db.ValidSourceRevision(spec.Pull.HeadOID) {
			return unavailable, ctx.Err()
		}
		if _, err := run("cat-file", "-e", spec.Pull.HeadOID+"^{commit}"); err != nil {
			return unavailable, ctx.Err()
		}
	}
	// With rename detection off Git reports both affected names independently.
	status, err := run("status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--untracked-files=all", "--no-renames", "--ignore-submodules=all", "-z")
	if err != nil {
		return unavailable, ctx.Err()
	}
	obs, ok := parseChangeStatus(status)
	if !ok {
		return unavailable, ctx.Err()
	}
	// A branch literally named "(detached)" has the same status header.
	if obs.Branch == "(detached)" {
		branch, err := run("branch", "--show-current")
		if err != nil || (branch != "" && branch != "(detached)\n") {
			return unavailable, ctx.Err()
		}
		obs.Branch = strings.TrimSuffix(branch, "\n")
	}
	obs.ObservedAt = unavailable.ObservedAt
	if base == "" {
		return obs, ctx.Err()
	}
	obs.Base = base
	obs.CommittedPaths = committedChangePaths(run, base, obs.Head)
	if obs.CommittedPaths == nil {
		obs.BaseReason = "base_unavailable"
	}
	if current, err := run("rev-parse", "HEAD"); err != nil || current != obs.Head+"\n" {
		return unavailable, ctx.Err()
	}
	return obs, ctx.Err()
}

func committedChangePaths(run func(...string) (string, error), base, head string) *[]string {
	if !db.ValidSourceRevision(base) {
		return nil
	}
	if _, err := run("merge-base", "--is-ancestor", base, head); err != nil {
		return nil
	}
	out, err := run(gitclone.DiffArgs("--name-only", "-z", "--no-renames", "--ignore-submodules=all", base, head, "--")...)
	if err != nil {
		return nil
	}
	paths := []string{}
	for out != "" {
		name, rest, ok := strings.Cut(out, "\x00")
		if !ok || name == "." || !fs.ValidPath(name) {
			return nil
		}
		paths = append(paths, name)
		out = rest
	}
	slices.Sort(paths)
	return &paths
}

func parseChangeStatus(out string) (ChangeObservation, bool) {
	var obs ChangeObservation
	paths := []string{}
	for out != "" {
		record, rest, ok := strings.Cut(out, "\x00")
		if !ok || !utf8.ValidString(record) {
			return ChangeObservation{}, false
		}
		out = rest
		var name string
		switch {
		case strings.HasPrefix(record, "# branch.oid "):
			obs.Head = strings.TrimPrefix(record, "# branch.oid ")
			continue
		case strings.HasPrefix(record, "# branch.head "):
			obs.Branch = strings.TrimPrefix(record, "# branch.head ")
			continue
		case strings.HasPrefix(record, "# "):
			continue
		case strings.HasPrefix(record, "? "):
			name = record[2:]
		case strings.HasPrefix(record, "1 "), strings.HasPrefix(record, "u "):
			// Porcelain v2 ordinary and unmerged records have 8 and 10
			// fixed fields respectively. The remainder is a literal path.
			fields := 8
			if record[0] == 'u' {
				fields = 10
			}
			parts := strings.SplitN(record, " ", fields+1)
			if len(parts) != fields+1 {
				return ChangeObservation{}, false
			}
			name = parts[fields]
		default:
			return ChangeObservation{}, false
		}
		if name == "." || !fs.ValidPath(name) {
			return ChangeObservation{}, false
		}
		paths = append(paths, name)
	}
	if !db.ValidSourceRevision(obs.Head) || obs.Branch == "" {
		return ChangeObservation{}, false
	}
	slices.Sort(paths)
	obs.Paths = new(slices.Compact(paths))
	return obs, true
}
