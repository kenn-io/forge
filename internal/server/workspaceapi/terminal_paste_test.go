//go:build !windows

package workspaceapi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/ptyowner"
	ptyruntime "go.kenn.io/forge/internal/ptyowner/runtime"
	"go.kenn.io/forge/internal/workspace/localruntime"
)

func TestAgentPaste(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	dir := t.TempDir()
	const script = "stty -echo && printf 'paste:ready' && cat > paste && printf 'paste:done'"
	mgr := localruntime.NewManager(localruntime.Options{
		Targets: []localruntime.LaunchTarget{{
			Key: "sh", Kind: localruntime.LaunchTargetAgent, Available: true,
			Command: []string{"/bin/sh", "-c", script},
		}},
		PtyOwnerRuntime: ptyruntime.New(&ptyowner.Client{Root: t.TempDir(), InProcess: true}, nil),
	})
	t.Cleanup(mgr.Shutdown)
	info, err := mgr.Launch(t.Context(), "ws", dir, "sh")
	require.NoError(err)
	t.Cleanup(func() { mgr.StopWorkspace(context.WithoutCancel(t.Context()), "ws") })
	attachment, err := mgr.AttachSession("ws", info.Key)
	require.NoError(err)
	url, _ := runtimeTerminalTestServer(t, attachment)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{CompressionMode: websocket.CompressionContextTakeover})
	if resp != nil && resp.Body != nil {
		t.Cleanup(func() { _ = resp.Body.Close() })
	}
	require.NoError(err)
	defer conn.CloseNow()
	waitFor := func(marker string) {
		t.Helper()
		var output strings.Builder
		for {
			_, data, err := conn.Read(ctx)
			require.NoError(err, "waiting for %s", marker)
			output.Write(data)
			if strings.Contains(output.String(), marker) {
				return
			}
		}
	}
	waitFor("paste:ready")
	paste := numberedPaste(3200)
	require.NoError(conn.Write(ctx, websocket.MessageBinary, paste))
	require.NoError(conn.Write(ctx, websocket.MessageBinary, []byte{4}))
	waitFor("paste:done")
	got, err := os.ReadFile(filepath.Join(dir, "paste"))
	require.NoError(err)
	require.Equal(paste, got)
}

func numberedPaste(lines int) []byte {
	var paste []byte
	for i := range lines {
		paste = fmt.Appendf(paste, "%063d\n", i)
	}
	return paste
}
