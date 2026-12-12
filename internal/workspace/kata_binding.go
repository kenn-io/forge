package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/kata"
	"go.kenn.io/kit/atomicfile"
	"go.kenn.io/kit/fslink"
)

func copyKataProjectBinding(source, destination string, metadata *db.WorkspaceKataMetadata) error {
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

// bindKataWorktree prepares a fresh Kata task worktree: local-project
// workspaces get the project's .kata.toml, and every Kata workspace gets the
// selected daemon pinned.
func (m *Manager) bindKataWorktree(ctx context.Context, ws *db.Workspace) error {
	if ws.KataMetadata == nil {
		return errors.New("kata workspace has no Kata metadata")
	}
	if ws.ProjectID != "" {
		project, err := m.workspaceProject(ctx, ws)
		if err == nil {
			err = copyKataProjectBinding(project.LocalPath, ws.WorktreePath, ws.KataMetadata)
			if err != nil {
				err = fmt.Errorf("copy Kata project binding from %s: %w", project.LocalPath, err)
			}
		}
		if err != nil {
			return err
		}
	}
	return pinKataDaemon(ws.WorktreePath, ws.KataMetadata.DaemonID)
}

// pinKataDaemon records the daemon selected in Forge in the workspace's
// .kata.local.toml so Kata commands in the worktree reach the same daemon.
// The file names the catalog entry only; Kata reads credentials from the
// user's own catalog at run time. With no catalog, Kata uses its local daemon
// and nothing is written.
func pinKataDaemon(destination, daemonID string) error {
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
	file, err := os.OpenFile(filepath.Join(destination, ".kata.local.toml"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("pin Kata daemon %q: %w", daemonID, err)
	}
	if err := toml.NewEncoder(file).Encode(doc); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
