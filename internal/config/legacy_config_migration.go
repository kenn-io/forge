package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.kenn.io/kit/atomicfile"
)

const legacyConfigMigrationMarker = ".legacy-config-migrated"

var legacyConfigValueReplacements = [][2]string{
	{"MIDDLEMAN_GITHUB_TOKEN", "KENN_FORGE_GITHUB_TOKEN"},
	{"MIDDLEMAN_GITLAB_TOKEN", "KENN_FORGE_GITLAB_TOKEN"},
	{"MIDDLEMAN_FORGEJO_TOKEN", "KENN_FORGE_FORGEJO_TOKEN"},
	{"MIDDLEMAN_GITEA_TOKEN", "KENN_FORGE_GITEA_TOKEN"},
}

func migrateLegacyConfig(configPath string) error {
	if os.Getenv("KENN_FORGE_HOME") != "" ||
		filepath.Clean(configPath) != filepath.Clean(DefaultConfigPath()) {
		return nil
	}

	oldHome := legacyDefaultHome()
	newHome := DefaultDataDir()
	markerPath := filepath.Join(newHome, legacyConfigMigrationMarker)
	source, markerVersion, err := readLegacyConfigSource(oldHome, newHome)
	if err != nil || source == nil {
		return err
	}

	sourcePath := filepath.Join(oldHome, "config.toml")
	sourceInfo, err := os.Stat(sourcePath)
	if err != nil {
		return fmt.Errorf("inspect legacy config %s: %w", sourcePath, err)
	}
	legacyConfig, err := Load(sourcePath)
	if err != nil {
		return fmt.Errorf("load legacy config %s for migration to %s: %w", sourcePath, configPath, err)
	}
	transformed, err := transformLegacyConfig(source, oldHome, newHome)
	if err != nil {
		return fmt.Errorf("transform legacy config %s: %w", sourcePath, err)
	}

	if err := os.MkdirAll(newHome, 0o700); err != nil {
		return fmt.Errorf("create Kenn Forge config directory %s: %w", newHome, err)
	}
	tmp, err := os.CreateTemp(newHome, ".legacy-config-*.toml")
	if err != nil {
		return fmt.Errorf("create migrated config beside %s: %w", configPath, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(sourceInfo.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("preserve legacy config mode from %s: %w", sourcePath, err)
	}
	if _, err := tmp.Write(transformed); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write migrated config for %s: %w", configPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close migrated config for %s: %w", configPath, err)
	}
	if _, err := Load(tmpPath); err != nil {
		return fmt.Errorf("validate legacy config migration from %s to %s: %w", sourcePath, configPath, err)
	}

	if err := copyLegacyCredentialPaths(legacyConfig, oldHome, newHome); err != nil {
		return err
	}

	destination, err := os.ReadFile(configPath)
	action, err := decideLegacyDestination(markerVersion, destination, err, transformed, configPath)
	if err != nil {
		return err
	}
	switch action {
	case legacyKeepDestination:
		// The existing config stays as is; only the marker is written.
	case legacyPublishMigrated:
		if err := atomicfile.Replace(tmpPath, configPath); err != nil {
			return fmt.Errorf("publish migrated config %s: %w", configPath, err)
		}
	case legacyConflictingDestination:
		return fmt.Errorf("legacy config %s conflicts with existing Kenn Forge config %s", sourcePath, configPath)
	}

	return writeLegacyConfigMigrationMarker(markerPath)
}

type legacyDestinationAction int

const (
	legacyKeepDestination legacyDestinationAction = iota
	legacyPublishMigrated
	legacyConflictingDestination
)

// decideLegacyDestination says what a daemon start does with the config at
// configPath once a legacy config is pending. destination and readErr are the
// result of reading configPath.
func decideLegacyDestination(
	markerVersion string,
	destination []byte,
	readErr error,
	transformed []byte,
	configPath string,
) (legacyDestinationAction, error) {
	switch {
	case markerVersion == "v1\n":
		if readErr != nil {
			return 0, fmt.Errorf("complete legacy config migration to %s: %w", configPath, readErr)
		}
		return legacyKeepDestination, nil
	case errors.Is(readErr, os.ErrNotExist):
		return legacyPublishMigrated, nil
	case readErr != nil:
		return 0, fmt.Errorf("inspect Kenn Forge config %s: %w", configPath, readErr)
	case bytes.Equal(destination, transformed):
		return legacyKeepDestination, nil
	case bytes.Equal(destination, []byte(defaultConfigContents())):
		return legacyPublishMigrated, nil
	default:
		return legacyConflictingDestination, nil
	}
}

// LoadPending reads local daemon settings as the first start would leave
// them. A missing or untouched default config reads as the pending legacy
// config or the generated default, without writing either one.
func LoadPending(path string) (*Config, error) {
	cfg, loadErr := LoadForLocalClient(path)
	if loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
		return cfg, loadErr
	}
	if filepath.Clean(path) != filepath.Clean(DefaultConfigPath()) {
		return cfg, loadErr
	}
	body, err := pendingDefaultConfigBody(path, loadErr == nil)
	if err != nil || body == nil {
		return reloadPublished(path, cfg, err)
	}
	cfg, err = decodeConfig(path, body, Overrides{localClient: true})
	if err != nil {
		return cfg, err
	}
	return cfg, cfg.validate()
}

// reloadPublished reads path again when LoadPending found it missing and
// another process published it before the pending body was computed.
func reloadPublished(path string, cfg *Config, err error) (*Config, error) {
	if cfg == nil && err == nil {
		return LoadForLocalClient(path)
	}
	return cfg, err
}

// pendingDefaultConfigBody returns the config body the first daemon start
// would publish at the default path, or nil when it leaves an existing config
// alone.
func pendingDefaultConfigBody(path string, exists bool) ([]byte, error) {
	var source []byte
	var marker string
	oldHome, newHome := legacyDefaultHome(), DefaultDataDir()
	if os.Getenv("KENN_FORGE_HOME") == "" {
		var err error
		if source, marker, err = readLegacyConfigSource(oldHome, newHome); err != nil {
			return nil, err
		}
	}
	body := []byte(defaultConfigContents())
	if source != nil {
		body, _ = transformLegacyConfig(source, oldHome, newHome)
	}
	if source == nil {
		if exists {
			return nil, nil
		}
		return body, nil
	}
	destination, readErr := os.ReadFile(path)
	action, err := decideLegacyDestination(marker, destination, readErr, body, path)
	if err != nil || action != legacyPublishMigrated {
		return nil, err
	}
	return body, nil
}

// readLegacyConfigSource returns the legacy config a daemon start would
// migrate, or nil when none is pending, along with the migration marker.
func readLegacyConfigSource(oldHome, newHome string) ([]byte, string, error) {
	markerVersion, err := readLegacyConfigMigrationMarker(filepath.Join(newHome, legacyConfigMigrationMarker))
	if err != nil || markerVersion == "v2\n" {
		return nil, markerVersion, err
	}
	sourcePath := filepath.Join(oldHome, "config.toml")
	source, err := os.ReadFile(sourcePath)
	if errors.Is(err, os.ErrNotExist) {
		if markerVersion == "v1\n" {
			return nil, markerVersion, fmt.Errorf("complete legacy config migration from %s: source config is missing", sourcePath)
		}
		return nil, markerVersion, nil
	}
	if err != nil {
		return nil, markerVersion, fmt.Errorf("read legacy config %s: %w", sourcePath, err)
	}
	return source, markerVersion, nil
}

func transformLegacyConfig(body []byte, oldHome, newHome string) ([]byte, error) {
	out := bytes.Clone(body)
	for _, replacement := range legacyConfigValueReplacements {
		out = bytes.ReplaceAll(out, []byte(`"`+replacement[0]+`"`), []byte(`"`+replacement[1]+`"`))
		out = bytes.ReplaceAll(out, []byte(`'`+replacement[0]+`'`), []byte(`'`+replacement[1]+`'`))
	}
	out = bytes.ReplaceAll(out, []byte(filepath.Clean(oldHome)), []byte(filepath.Clean(newHome)))
	return out, nil
}

func copyLegacyCredentialPaths(cfg *Config, oldHome, newHome string) error {
	var paths []string
	for _, repo := range cfg.Repos {
		paths = append(paths, repo.TokenFile)
	}
	for _, platform := range cfg.Platforms {
		paths = append(paths, platform.TokenFile)
	}
	for _, owner := range cfg.GitHubOwnerTokens {
		paths = append(paths, owner.TokenFile)
	}
	for _, app := range cfg.GitHubApps {
		paths = append(paths, app.PrivateKeyPath)
	}

	seen := make(map[string]struct{})
	for _, sourcePath := range paths {
		destinationPath, contained := rebaseLegacyPath(sourcePath, oldHome, newHome)
		if sourcePath == "" || !contained {
			continue
		}
		if _, ok := seen[destinationPath]; ok {
			continue
		}
		seen[destinationPath] = struct{}{}
		if err := copyLegacyCredential(sourcePath, destinationPath); err != nil {
			return err
		}
	}
	return nil
}

func rebaseLegacyPath(sourcePath, oldHome, newHome string) (string, bool) {
	relative, err := filepath.Rel(filepath.Clean(oldHome), filepath.Clean(sourcePath))
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.Join(newHome, relative), true
}

func copyLegacyCredential(sourcePath, destinationPath string) error {
	body, err := os.ReadFile(sourcePath)
	if err != nil {
		return fmt.Errorf("read legacy credential %s for %s: %w", sourcePath, destinationPath, err)
	}
	info, err := os.Stat(sourcePath)
	if err != nil {
		return fmt.Errorf("inspect legacy credential %s for %s: %w", sourcePath, destinationPath, err)
	}
	if destination, err := os.ReadFile(destinationPath); err == nil {
		if bytes.Equal(destination, body) {
			return nil
		}
		return fmt.Errorf("legacy credential %s conflicts with existing destination %s", sourcePath, destinationPath)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect credential destination %s: %w", destinationPath, err)
	}
	if err := os.MkdirAll(filepath.Dir(destinationPath), 0o700); err != nil {
		return fmt.Errorf("create credential directory for %s: %w", destinationPath, err)
	}
	if err := os.WriteFile(destinationPath, body, info.Mode().Perm()); err != nil {
		return fmt.Errorf("copy legacy credential %s to %s: %w", sourcePath, destinationPath, err)
	}
	return nil
}

func readLegacyConfigMigrationMarker(markerPath string) (string, error) {
	body, err := os.ReadFile(markerPath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read legacy config migration marker %s: %w", markerPath, err)
	}
	if string(body) != "v1\n" && string(body) != "v2\n" {
		return "", fmt.Errorf("legacy config migration marker %s has unknown contents", markerPath)
	}
	return string(body), nil
}

func writeLegacyConfigMigrationMarker(markerPath string) error {
	if err := os.WriteFile(markerPath, []byte("v2\n"), 0o600); err != nil {
		return fmt.Errorf("write legacy config migration marker %s: %w", markerPath, err)
	}
	return nil
}

func legacyDefaultHome() string {
	return filepath.Join(homeDir(), ".config", "middleman")
}
