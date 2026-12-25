package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLoadCanonicalizesDataDir protects config identity at its owner. If
// loading leaves a relative path untouched, startup and reload can compare the
// same directory as two different instances after the working directory moves.
func TestLoadCanonicalizesDataDir(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	require.NoError(os.Mkdir(filepath.Join(root, "state"), 0o700))
	require.NoError(os.WriteFile(
		filepath.Join(root, "config.toml"),
		[]byte("data_dir = \"./state\"\n"),
		0o600,
	))
	t.Chdir(root)

	cfg, err := Load(filepath.Join(root, "config.toml"))
	require.NoError(err)
	expected, err := filepath.EvalSymlinks(filepath.Join(root, "state"))
	require.NoError(err)

	assert.Equal(t, expected, cfg.DataDir)
}

// TestLoadCanonicalizesMissingDataDirUnderSymlink protects startup identity.
// If loading resolves the same configured directory differently before and
// after creation, a background parent cannot discover the child it started.
func TestLoadCanonicalizesMissingDataDirUnderSymlink(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	target := filepath.Join(root, "target")
	alias := filepath.Join(root, "alias")
	require.NoError(os.Mkdir(target, 0o700))
	if err := os.Symlink(target, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	resolvedTarget, err := filepath.EvalSymlinks(target)
	require.NoError(err)
	configured := filepath.Join(alias, "missing", "state")
	configPath := filepath.Join(root, "config.toml")
	require.NoError(os.WriteFile(
		configPath,
		fmt.Appendf(nil, "data_dir = %q\n", configured),
		0o600,
	))

	before, err := Load(configPath)
	require.NoError(err)
	require.NoError(os.MkdirAll(before.DataDir, 0o700))
	after, err := Load(configPath)
	require.NoError(err)

	require.Equal(filepath.Join(resolvedTarget, "missing", "state"), before.DataDir)
	require.Equal(before.DataDir, after.DataDir)
}

// TestLoadReadsDataDirAsWritten protects the database a user chose. Resolving
// the file value from the starting directory opens a different, empty database.
func TestLoadReadsDataDirAsWritten(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	configDir := filepath.Join(root, "conf")
	for _, dir := range []string{home, configDir, filepath.Join(root, "elsewhere")} {
		require.NoError(t, os.Mkdir(dir, 0o700))
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Chdir(filepath.Join(root, "elsewhere"))

	for _, test := range []struct {
		written, want string
		relative      bool
	}{
		{written: "~", want: home},
		{written: "~/forge-data", want: filepath.Join(home, "forge-data")},
		{written: "data", want: filepath.Join(configDir, "data"), relative: true},
	} {
		t.Run(test.written, func(t *testing.T) {
			require := require.New(t)
			configPath := filepath.Join(configDir, "config.toml")
			require.NoError(os.WriteFile(
				configPath, fmt.Appendf(nil, "data_dir = %q\n", test.written), 0o600,
			))

			cfg, err := Load(configPath)
			require.NoError(err)
			want, err := CanonicalDataDir(test.want)
			require.NoError(err)

			assert.Equal(t, want, cfg.DataDir)
			assert.Equal(t, test.relative, cfg.DataDirWasRelative())
		})
	}
}

// TestLoadResolvesDataDirFromLinkedConfigTarget protects daemon identity:
// daemon commands load the canonical config path while serve loads the path it
// was given, and both must reach one data directory.
func TestLoadResolvesDataDirFromLinkedConfigTarget(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	target := filepath.Join(root, "target.toml")
	require.NoError(os.WriteFile(target, []byte("data_dir = \"data\"\n"), 0o600))
	require.NoError(os.Mkdir(filepath.Join(root, "links"), 0o700))
	link := filepath.Join(root, "links", "config.toml")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cfg, err := Load(link)
	require.NoError(err)
	want, err := CanonicalDataDir(filepath.Join(root, "data"))
	require.NoError(err)

	assert.Equal(t, want, cfg.DataDir)
}

// TestLoadResolvesDataDirFromLinkedConfigFolder protects daemon identity when a
// folder above the config file is a link: ".." must start at the same folder for
// the given path and the canonical one.
func TestLoadResolvesDataDirFromLinkedConfigFolder(t *testing.T) {
	require := require.New(t)
	root := t.TempDir()
	target := filepath.Join(root, "dotfiles", "forge")
	require.NoError(os.MkdirAll(target, 0o700))
	require.NoError(os.WriteFile(
		filepath.Join(target, "config.toml"), []byte("data_dir = \"../data\"\n"), 0o600,
	))
	link := filepath.Join(root, "forge")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	cfg, err := Load(filepath.Join(link, "config.toml"))
	require.NoError(err)
	want, err := CanonicalDataDir(filepath.Join(root, "dotfiles", "data"))
	require.NoError(err)

	assert.Equal(t, want, cfg.DataDir)
}
