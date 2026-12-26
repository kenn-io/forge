package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/forge/internal/procutil"
	"go.kenn.io/forge/internal/workspace/worktreegit"
)

// ChangeObservation is a live, names-only read. An empty list is evidence
// of a clean checkout. An absent list means Git could not answer.
type ChangeObservation struct {
	ObservedAt time.Time `json:"observed_at"`
	Head       string    `json:"head,omitempty"`
	Branch     string    `json:"branch,omitempty" doc:"Current local branch when known, even if paths are unavailable. Omitted for detached HEAD."`
	Paths      *[]string `json:"paths,omitzero" doc:"Staged, unstaged and untracked names, excluding ignored files and submodules."`
	Reason     string    `json:"reason,omitempty" doc:"Why the checkout could not be observed: not_ready or unavailable."`
}

// ObserveChanges bypasses the diff cache and never refreshes the index,
// downloads missing objects or asks the workspace runtime for input.
func (m *Manager) ObserveChanges(ctx context.Context, ws *Workspace) ChangeObservation {
	obs := ChangeObservation{ObservedAt: time.Now().UTC()}
	if ws.Status != "ready" {
		obs.Reason = "not_ready"
		return obs
	}
	status, err := m.readChangeStatus(ctx, ws)
	obs.Head, obs.Branch, obs.Paths = parseChangeStatus(status)
	if err != nil {
		slog.Debug("observe workspace changes", "workspace_id", ws.ID, "err", err)
		obs.Head, obs.Paths, obs.Reason = "", nil, "unavailable"
	}
	return obs
}

func (m *Manager) readChangeStatus(ctx context.Context, ws *Workspace) (string, error) {
	// This requires .git in the directory itself: an abandoned directory
	// inside another repository must not report that repository's changes.
	_, commonDir, err := worktreegit.ResolveDirs(ws.WorktreePath)
	if err != nil {
		return "", err
	}
	if !ws.ExternalWorktree {
		if owned, err := m.workspaceRegistrationMatches(ctx, commonDir, ws.WorktreePath, ws.ID); err != nil || !owned {
			return "", errors.Join(errors.New("checkout is not registered to this workspace"), err)
		}
	}
	// With rename detection off Git reports both affected names independently.
	cmd := worktreegit.Command(ctx, ws.WorktreePath, "--no-optional-locks", "-c", "core.fsmonitor=false",
		"status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--untracked-files=all", "--no-renames", "--ignore-submodules=all", "-z")
	cmd.Env = append(cmd.Env, "GIT_NO_LAZY_FETCH=1")
	var warnings bytes.Buffer
	cmd.Stderr = &warnings
	out, err := procutil.Output(ctx, cmd, "git subprocess capacity")
	if err != nil {
		return "", fmt.Errorf("git status: %w: %s", err, warnings.String())
	}
	// Git can exit successfully after skipping an unreadable directory.
	if warnings.Len() > 0 {
		return string(out), fmt.Errorf("git status is incomplete: %s", warnings.String())
	}
	if !utf8.Valid(out) {
		return string(out), errors.New("git status: a changed name is not UTF-8 and JSON cannot carry it")
	}
	return string(out), nil
}

func parseChangeStatus(out string) (head, branch string, _ *[]string) {
	paths := []string{}
	for record := range strings.SplitSeq(out, "\x00") {
		kind, rest, _ := strings.Cut(record, " ")
		switch kind {
		case "#":
			if oid, ok := strings.CutPrefix(rest, "branch.oid "); ok {
				if oid != "(initial)" { // A branch without commits has no HEAD.
					head = oid
				}
			} else if name, ok := strings.CutPrefix(rest, "branch.head "); ok && name != "(detached)" && utf8.ValidString(name) {
				branch = name
			}
		case "?":
			paths = append(paths, rest)
		case "1", "u":
			// The path is the last of 8 ordinary or 10 unmerged fields and
			// can itself contain spaces.
			fields := 8
			if kind == "u" {
				fields = 10
			}
			parts := strings.SplitN(rest, " ", fields)
			paths = append(paths, parts[len(parts)-1])
		}
	}
	// A name removed from the index but still on disk is reported twice.
	slices.Sort(paths)
	return head, branch, new(slices.Compact(paths))
}
