//go:build !windows

package config

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// A first daemon start can publish the migrated config after LoadPending saw
// it missing. The legacy source is a FIFO so the test controls that moment:
// reading it blocks until the config exists.
func TestLoadPendingConfigPublishedAfterMissingRead(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KENN_FORGE_HOME", "")
	t.Setenv("KENN_FORGE_DATA_DIR", "")
	require.NoError(t, os.Unsetenv("KENN_FORGE_DATA_DIR"))
	legacy := filepath.Join(home, ".config", "middleman")
	require.NoError(t, os.MkdirAll(legacy, 0o700))
	fifo := filepath.Join(legacy, "config.toml")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	path := DefaultConfigPath()
	require.NoFileExists(t, path)

	legacyBody := "[[repos]]\nowner = 'acme'\nname = 'widgets'\n"
	done := make(chan error, 1)
	go func() {
		w, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err != nil { // blocks until LoadPending reads the source
			done <- err
			return
		}
		defer w.Close()
		if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
			err = os.WriteFile(path, []byte(legacyBody), 0o600)
		}
		if err == nil {
			_, err = w.WriteString(legacyBody)
		}
		done <- err
	}()

	cfg, err := LoadPending(path)
	require.NoError(t, <-done)
	require.NoError(t, err)
	require.NotNil(t, cfg)
	require.Len(t, cfg.Repos, 1)
}
