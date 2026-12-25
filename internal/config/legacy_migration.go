package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/gofrs/flock"
	"go.kenn.io/kit/atomicfile"
)

const (
	legacyLockFile     = "middleman.lock"
	legacyDatabaseFile = "middleman.db"
	forgeDatabaseFile  = "forge.db"
)

// LoadOrCreate relocates legacy config and database state before loading it.
func LoadOrCreate(path string) (*Config, error) {
	return LoadOrCreateWithOverrides(path, Overrides{})
}

// LoadOrCreateWithOverrides initializes file defaults and applies startup flags.
func LoadOrCreateWithOverrides(path string, overrides Overrides) (*Config, error) {
	if err := migrateLegacyConfig(path); err != nil {
		return nil, err
	}
	if err := migrateLegacyDatabase(path); err != nil {
		return nil, err
	}
	if err := EnsureDefault(path); err != nil {
		return nil, err
	}
	cfg, err := LoadWithOverrides(path, overrides)
	if err != nil || (!cfg.upgradedRepositoryIDs && !cfg.upgradedRelay) {
		return cfg, err
	}
	// Persist in-place schema upgrades (integer repository IDs and [[relay]])
	// so later releases read the canonical file directly.
	if err := cfg.Save(path); err != nil {
		return nil, fmt.Errorf("save upgraded config: %w", err)
	}
	cfg.upgradedRepositoryIDs = false
	cfg.upgradedRelay = false
	return cfg, nil
}

func migrateLegacyDatabase(configPath string) error {
	sourceDir, destinationDir, err := legacyDatabaseDirectories(configPath)
	if err != nil {
		return err
	}
	if sourceDir == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(sourceDir, legacyDatabaseFile)); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect legacy database: %w", err)
	}
	destinationDir, err = effectiveLegacyDatabaseDestination(destinationDir)
	if err != nil {
		return err
	}

	legacyLock := flock.New(filepath.Join(sourceDir, legacyLockFile))
	locked, err := legacyLock.TryLock()
	if err != nil {
		return fmt.Errorf("acquire legacy runtime lock %s: %w", legacyLock.Path(), err)
	}
	if !locked {
		return fmt.Errorf("middleman daemon is still using %s", sourceDir)
	}
	defer func() { _ = legacyLock.Unlock() }()

	if err := os.MkdirAll(destinationDir, 0o700); err != nil {
		return fmt.Errorf("create Kenn Forge data directory %s: %w", destinationDir, err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		oldPath := filepath.Join(sourceDir, legacyDatabaseFile+suffix)
		newPath := filepath.Join(destinationDir, forgeDatabaseFile+suffix)
		if _, err := os.Stat(oldPath); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if _, err := os.Stat(newPath); err == nil {
			return fmt.Errorf("both legacy database %s and Kenn Forge database %s exist", oldPath, newPath)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	for _, suffix := range []string{"-wal", "-shm", ""} {
		oldPath := filepath.Join(sourceDir, legacyDatabaseFile+suffix)
		newPath := filepath.Join(destinationDir, forgeDatabaseFile+suffix)
		if _, err := os.Stat(oldPath); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := atomicfile.Replace(oldPath, newPath); err != nil {
			return fmt.Errorf("move legacy database %s to %s: %w", oldPath, newPath, err)
		}
	}
	return nil
}

func effectiveLegacyDatabaseDestination(configuredDir string) (string, error) {
	dataDir, ok := os.LookupEnv("KENN_FORGE_DATA_DIR")
	if !ok {
		return configuredDir, nil
	}
	if strings.TrimSpace(dataDir) == "" {
		return "", errors.New("KENN_FORGE_DATA_DIR must not be empty")
	}
	return CanonicalDataDir(dataDir)
}

func legacyDatabaseDirectories(configPath string) (string, string, error) {
	if _, err := os.Stat(configPath); err == nil {
		dataDir, err := configuredDataDir(configPath)
		if err != nil {
			return "", "", err
		}
		if os.Getenv("KENN_FORGE_HOME") == "" && filepath.Clean(configPath) == filepath.Clean(DefaultConfigPath()) {
			oldDefault := legacyDefaultHome()
			// An empty dataDir has no configured folder to take a database from.
			if dataDir != "" {
				exists, err := legacyDatabaseExists(dataDir)
				if err != nil || exists {
					return dataDir, dataDir, err
				}
				legacyDataDir, mapped := legacyDataDirectory(dataDir, oldDefault)
				if mapped && filepath.Clean(legacyDataDir) != filepath.Clean(dataDir) {
					exists, err = legacyDatabaseExists(legacyDataDir)
					if err != nil || exists {
						return legacyDataDir, dataDir, err
					}
				}
			}
			exists, err := legacyDatabaseExists(oldDefault)
			if err != nil || exists {
				return oldDefault, dataDir, err
			}
		}
		return dataDir, dataDir, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	if os.Getenv("KENN_FORGE_HOME") != "" || filepath.Clean(configPath) != filepath.Clean(DefaultConfigPath()) {
		return "", "", nil
	}
	return legacyDefaultHome(), DefaultDataDir(), nil
}

func legacyDataDirectory(dataDir, oldDefault string) (string, bool) {
	home, homeErr := CanonicalDataDir(DefaultDataDir())
	dataDir, dirErr := CanonicalDataDir(dataDir)
	relative, err := filepath.Rel(home, dataDir)
	if errors.Join(homeErr, dirErr, err) != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false
	}
	return filepath.Join(oldDefault, relative), true
}

func legacyDatabaseExists(dataDir string) (bool, error) {
	_, err := os.Stat(filepath.Join(dataDir, legacyDatabaseFile))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func configuredDataDir(configPath string) (string, error) {
	body, err := os.ReadFile(configPath)
	if err != nil {
		return "", err
	}
	var raw struct {
		DataDir string `toml:"data_dir"`
	}
	if _, err := toml.Decode(string(body), &raw); err != nil {
		return "", fmt.Errorf("parse config %s: %w", configPath, err)
	}
	dataDir, _, err := resolveFileDataDir(configPath, raw.DataDir)
	if err != nil {
		// A valid override replaces a folder that cannot resolve, as in
		// decodeConfig; "" tells the caller there is no configured folder.
		if override, overrideErr := effectiveLegacyDatabaseDestination(""); overrideErr == nil && override != "" {
			return "", nil
		}
		return "", err
	}
	if dataDir == "" {
		return DefaultDataDir(), nil
	}
	return dataDir, nil
}
