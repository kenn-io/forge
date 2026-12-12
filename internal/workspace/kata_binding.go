package workspace

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"go.kenn.io/forge/internal/db"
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
		return fmt.Errorf("Kata project binding is too large")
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
		return fmt.Errorf("Kata project binding no longer matches the selected project")
	}
	return atomicfile.WriteFile(filepath.Join(destination, ".kata.toml"), data, atomicfile.WithCreatePerm(0o644))
}
