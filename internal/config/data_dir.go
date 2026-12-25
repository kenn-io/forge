package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"go.kenn.io/forge/internal/pathidentity"
)

// resolveFileDataDir reads a data_dir value as written in the config file at
// configPath: ~ is the user's home, and a relative path starts at the config
// file's folder. relative reports the latter. A linked config file resolves to
// its target first, so every spelling of its path reaches one data directory.
func resolveFileDataDir(configPath, written string) (dataDir string, relative bool, err error) {
	expanded := normalizeTokenFilePath("", written)
	if expanded == "" || filepath.IsAbs(expanded) {
		return expanded, false, nil
	}
	if resolved, err := filepath.EvalSymlinks(configPath); err == nil {
		configPath = resolved
	}
	dataDir, err = filepath.Abs(filepath.Join(filepath.Dir(configPath), expanded))
	if err != nil {
		return "", true, fmt.Errorf("resolve data directory: %w", err)
	}
	return dataDir, true, nil
}

// CanonicalDataDir returns one stable identity for a configured data directory.
// Existing symlink and filename-case aliases resolve to the filesystem's stored
// path; a not-yet-created path is still made absolute so reload comparisons do
// not depend on process cwd.
func CanonicalDataDir(dataDir string) (string, error) {
	absolute, err := filepath.Abs(dataDir)
	if err != nil {
		return "", fmt.Errorf("resolve data directory: %w", err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err == nil {
		return canonicalExistingDataDir(resolved)
	}
	if !os.IsNotExist(err) {
		return "", fmt.Errorf("resolve data directory symlinks: %w", err)
	}

	missing := make([]string, 0, 2)
	ancestor := absolute
	for {
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return filepath.Clean(absolute), nil
		}
		missing = append(missing, filepath.Base(ancestor))
		ancestor = parent
		resolved, err = filepath.EvalSymlinks(ancestor)
		if err == nil {
			resolved, err = canonicalExistingDataDir(resolved)
			if err != nil {
				return "", err
			}
			for _, component := range slices.Backward(missing) {
				resolved = filepath.Join(resolved, component)
			}
			return filepath.Clean(resolved), nil
		}
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("resolve data directory symlinks: %w", err)
		}
	}
}

func canonicalExistingDataDir(dataDir string) (string, error) {
	canonical, err := pathidentity.CanonicalExisting(dataDir)
	if err != nil {
		return "", fmt.Errorf("resolve data directory casing: %w", err)
	}
	return filepath.Clean(canonical), nil
}
