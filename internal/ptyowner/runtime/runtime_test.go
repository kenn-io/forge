package runtime

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/ptyowner"
)

func TestForwardResumesAtFirstUndeliveredByte(t *testing.T) {
	p := &ownedPTY{output: make(chan []byte, 8)}
	forward := func(offset uint64, chunks ...string) {
		t.Helper()
		output := make(chan []byte, len(chunks))
		for _, chunk := range chunks {
			output <- []byte(chunk)
		}
		close(output)
		require.False(t, p.forward(t.Context(), &ptyowner.Attachment{
			OutputOffset: &offset, Output: output,
		}))
	}

	// Initial attachment starts partway through the shell's history.
	forward(100, "\x1b[2Jprompt")
	forward(100, "\x1b[2Jprompt") // no new output
	// The window moved. Another identical prompt was printed during the gap.
	forward(104, "pro", "mptprompt", "live")
	forward(104, "promptpromptlive")
	// A longer gap rolled all previously seen bytes out of the window.
	forward(1000, "retained")
	close(p.output)
	var got []string
	for chunk := range p.output {
		got = append(got, string(chunk))
	}
	assert.Equal(t, []string{"\x1b[2Jprompt", "prompt", "live", "retained"}, got)
}

func TestHasRelativePathSyntaxRejectsWindowsPathForms(t *testing.T) {
	assert := assert.New(t)

	assert.False(hasRelativePathSyntax("tool.exe"))
	assert.True(hasRelativePathSyntax(`dir\\tool.exe`))
	assert.True(hasRelativePathSyntax("./tool.exe"))
	assert.True(hasRelativePathSyntax("C:tool.exe"))
}

func TestResolveExecutableRejectsPathSyntaxEvenIfPATHContainsMatch(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cases := []string{"./tool.exe", "C:tool.exe"}
	if runtime.GOOS != "windows" {
		name := `dir\tool`
		exe := filepath.Join(dir, name)
		require.NoError(os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0o755))
		cases = append(cases, name)
	}

	for _, name := range cases {
		_, err := ResolveExecutable(name)
		require.Error(err)
		assert.Contains(err.Error(), "relative paths resolve inside")
	}
}
