//go:build windows

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fakeCLIPath(dir, name string) string {
	return filepath.Join(dir, name+".cmd")
}

func fakeGHCLIScript(t *testing.T, opts fakeGHCLIOptions) string {
	t.Helper()
	script := "@echo off\r\n"
	script += "echo %*>>\"%FAKE_GH_ARGV%\"\r\n"
	if opts.SleepSeconds > 0 {
		script += ":loop\r\ngoto loop\r\n"
	}
	if opts.Stderr != "" {
		script += "echo " + opts.Stderr + " 1>&2\r\n"
	}
	if opts.Stdout != "" {
		script += "echo " + opts.Stdout + "\r\n"
	}
	script += fmt.Sprintf("exit /b %d\r\n", opts.ExitCode)
	return script
}

func fakeGHCLIRejectHostnameThenBareScript() string {
	return "@echo off\r\n" +
		"set \"ARGS=%*\"\r\n" +
		"echo %*>>\"%FAKE_GH_ARGV%\"\r\n" +
		"if not \"%ARGS:--hostname=%\"==\"%ARGS%\" (\r\n" +
		"  echo unknown flag: --hostname 1>&2\r\n" +
		"  exit /b 2\r\n" +
		")\r\n" +
		"echo gh-secret-bare\r\n" +
		"exit /b 0\r\n"
}

func fakeGHCLIRejectHostnameScript() string {
	return "@echo off\r\n" +
		"echo %*>>\"%FAKE_GH_ARGV%\"\r\n" +
		"echo unknown flag: --hostname 1>&2\r\n" +
		"exit /b 2\r\n"
}

// TestLoadReadsWindowsDataDirAsWritten protects the database a user chose:
// Windows spellings of home and of the drive root are not folders beside the
// config file.
func TestLoadReadsWindowsDataDirAsWritten(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	require.NoError(t, os.Mkdir(home, 0o700))
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	onDrive := filepath.VolumeName(root) + `\forge-data`

	for _, test := range []struct{ written, want string }{
		{written: `~\forge-data`, want: filepath.Join(home, "forge-data")},
		{written: `\forge-data`, want: onDrive},
		{written: "/forge-data", want: onDrive},
	} {
		t.Run(test.written, func(t *testing.T) {
			require := require.New(t)
			configPath := filepath.Join(root, "config.toml")
			require.NoError(os.WriteFile(
				configPath, fmt.Appendf(nil, "data_dir = %q\n", test.written), 0o600,
			))

			cfg, err := Load(configPath)
			require.NoError(err)
			want, err := CanonicalDataDir(test.want)
			require.NoError(err)

			assert.Equal(t, want, cfg.DataDir)
			assert.False(t, cfg.DataDirWasRelative())
		})
	}
}

// TestLoadRejectsDriveRelativeDataDir protects the database a user chose: a
// drive without a root is not a folder beside the config file.
func TestLoadRejectsDriveRelativeDataDir(t *testing.T) {
	for _, written := range []string{"C:", "D:data"} {
		t.Run(written, func(t *testing.T) {
			require := require.New(t)
			configPath := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(os.WriteFile(
				configPath, fmt.Appendf(nil, "data_dir = %q\n", written), 0o600,
			))

			_, err := Load(configPath)
			require.ErrorContains(err, "resolve data directory")
			require.ErrorContains(err, "full path")
		})
	}
}
