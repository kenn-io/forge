package main

import (
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// forgeProgramsDir holds the programs forgeProgram creates. TestMain owns and
// removes it.
var forgeProgramsDir string

// programSettings replaces the variables a release build sets with -ldflags -X.
type programSettings struct {
	Version           string
	PublishGatePath   string
	ServeGatePath     string
	ReadinessGatePath string
	ShutdownDelay     string
	StartTimeout      string
}

const programSettingsSuffix = ".test-settings.json"

// forgeProgram returns an executable that runs the real kenn-forge command. It
// is this test executable under another name, so nothing is compiled. The
// settings file beside it tells TestMain to run main, and still applies when
// the program starts itself again in the background.
func forgeProgram(t *testing.T, settings programSettings) string {
	t.Helper()
	if testing.Short() {
		t.Skip("test launches a real kenn-forge daemon")
	}
	executable, err := os.Executable()
	require.NoError(t, err)
	dir, err := os.MkdirTemp(forgeProgramsDir, "forge-")
	require.NoError(t, err)
	program := filepath.Join(dir, "kenn-forge")
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	require.NoError(t, linkOrCopyProgram(executable, program))
	data, err := json.Marshal(settings)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(program+programSettingsSuffix, data, 0o600))
	return program
}

func linkOrCopyProgram(source, target string) error {
	// Windows cannot remove a link to an executable that is still running.
	if runtime.GOOS != "windows" && os.Link(source, target) == nil {
		return nil
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}

// applyProgramSettings reports whether this process was started through
// forgeProgram, and applies its settings if so.
func applyProgramSettings() bool {
	executable, err := os.Executable()
	if err != nil {
		panic(err)
	}
	// macOS reports the symlink a program was started through.
	if resolved, err := filepath.EvalSymlinks(executable); err == nil {
		executable = resolved
	}
	data, err := os.ReadFile(executable + programSettingsSuffix)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		panic(err)
	}
	var settings programSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		panic(err)
	}
	if settings.Version != "" {
		version = settings.Version
	}
	runtimePublishGatePath = settings.PublishGatePath
	runtimeServeGatePath = settings.ServeGatePath
	backgroundReadinessGatePath = settings.ReadinessGatePath
	runtimeShutdownDelay = settings.ShutdownDelay
	if settings.StartTimeout != "" {
		backgroundStartTimeout, err = time.ParseDuration(settings.StartTimeout)
		if err != nil {
			panic(err)
		}
	}
	return true
}
