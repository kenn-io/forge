package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/kata"
	"go.kenn.io/kit/atomicfile"
	"go.kenn.io/kit/fslink"
)

func copyKataProjectBinding(source, destination string, metadata *db.WorkspaceKataMetadata, keep bool) error {
	if keep {
		if _, err := os.Lstat(filepath.Join(destination, ".kata.toml")); err == nil {
			return nil
		}
	}
	file, err := fslink.OpenRegular(filepath.Join(source, ".kata.toml"))
	if err != nil {
		return err
	}
	defer file.Close()
	const maxSize = 64 * 1024
	data, err := io.ReadAll(io.LimitReader(file, maxSize+1))
	if err != nil {
		return err
	}
	if len(data) > maxSize {
		return errors.New("kata project binding is too large")
	}
	var doc struct {
		Version int `toml:"version"`
		Project struct {
			UID      string `toml:"uid"`
			Name     string `toml:"name"`
			Identity string `toml:"identity"`
		} `toml:"project"`
	}
	if _, err := toml.Decode(string(data), &doc); err != nil {
		return err
	}
	name := strings.TrimSpace(doc.Project.Name)
	if name == "" {
		identity := strings.TrimSpace(doc.Project.Identity)
		name = identity[strings.LastIndexAny(identity, "/:")+1:]
	}
	if metadata == nil || doc.Version != 1 || name == "" || name != strings.TrimSpace(metadata.ProjectName) ||
		(strings.TrimSpace(doc.Project.UID) != "" && strings.TrimSpace(doc.Project.UID) != strings.TrimSpace(metadata.ProjectUID)) {
		return errors.New("kata project binding no longer matches the selected project")
	}
	if err := atomicfile.WriteFile(filepath.Join(destination, ".kata.toml"), data, atomicfile.WithCreatePerm(0o644)); err != nil {
		return err
	}
	return nil
}

// bindKataWorktree prepares a Kata task worktree: local-project workspaces
// get the project's .kata.toml, and every Kata workspace gets the selected
// daemon pinned. With keep set, a binding already in the worktree stays, so
// a recovered worktree keeps its staged and working files.
func (m *Manager) bindKataWorktree(ctx context.Context, ws *db.Workspace, keep bool) error {
	if ws.KataMetadata == nil {
		return errors.New("kata workspace has no Kata metadata")
	}
	if ws.ProjectID != "" {
		project, err := m.workspaceProject(ctx, ws)
		if err == nil {
			err = copyKataProjectBinding(project.LocalPath, ws.WorktreePath, ws.KataMetadata, keep)
			if err != nil {
				err = fmt.Errorf("copy Kata project binding from %s: %w", project.LocalPath, err)
			}
		}
		if err != nil {
			return err
		}
	}
	return pinKataDaemon(ctx, ws.WorktreePath, ws.KataMetadata.DaemonID, keep)
}

// pinKataDaemon records the daemon selected in Forge in the workspace's
// .kata.local.toml so Kata commands in the worktree reach the same daemon.
// The file names the catalog entry only; Kata reads credentials from the
// user's own catalog at run time. With no catalog, Kata uses its local daemon
// and nothing is written.
func pinKataDaemon(ctx context.Context, destination, daemonID string, keep bool) error {
	catalog, err := kata.LoadCatalog()
	if err != nil {
		return fmt.Errorf("load Kata daemon catalog: %w", err)
	}
	if !catalog.Declared() {
		return nil
	}
	daemonID = strings.TrimSpace(daemonID)
	found := false
	for _, daemon := range catalog.Daemons {
		if daemon.ID == daemonID {
			found = true
			break
		}
	}
	if !found {
		return fmt.Errorf("kata daemon %q is not in the Kata daemon catalog", daemonID)
	}
	type server struct {
		Daemon string `toml:"daemon"`
	}
	doc := struct {
		Version int    `toml:"version"`
		Server  server `toml:"server"`
	}{Version: 1, Server: server{Daemon: daemonID}}
	if err := EnsureGeneratedContextFilesIgnored(ctx, destination, []string{".kata.local.toml"}); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(destination, ".kata.local.toml"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if keep && errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("pin Kata daemon %q: %w", daemonID, err)
	}
	if err := toml.NewEncoder(file).Encode(doc); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

// copiedKataSource returns the project checkout setup copied .kata.toml from,
// or "" when the workspace has no such copy.
func (m *Manager) copiedKataSource(ctx context.Context, ws *Workspace) string {
	if ws == nil || ws.ProjectID == "" || ws.KataMetadata == nil {
		return ""
	}
	project, err := m.workspaceProject(ctx, ws)
	if err != nil || project == nil {
		return ""
	}
	return project.LocalPath
}

// dropCopiedKataBinding hides an untracked .kata.toml that matches the one in
// kataSource, the project checkout setup copied it from. It isn't the user's
// work; once the user edits it, it shows again.
func dropCopiedKataBinding(ctx context.Context, worktreePath, kataSource string, files []string) []string {
	if kataSource == "" || !slices.Contains(files, ".kata.toml") {
		return files
	}
	untracked, err := gitOutput(ctx, worktreePath, "ls-files", "--others", "--exclude-standard", "--", ".kata.toml")
	if err != nil || strings.TrimSpace(untracked) == "" {
		return files
	}
	copied, err := os.ReadFile(filepath.Join(worktreePath, ".kata.toml"))
	source, srcErr := os.ReadFile(filepath.Join(kataSource, ".kata.toml"))
	if err != nil || srcErr != nil || !bytes.Equal(copied, source) {
		return files
	}
	return slices.DeleteFunc(slices.Clone(files), func(f string) bool { return f == ".kata.toml" })
}
