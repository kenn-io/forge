//go:build !windows

package workspaceapi

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
)

func TestAgentHookCancelStopsCheckoutLookup(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\ncase \"$*\" in *rev-parse*) : > \"$LOOKUP_MARKER\"; exec /bin/sleep 2 ;; esac\n"), 0o755))
	t.Setenv("LOOKUP_MARKER", marker)
	t.Setenv("PATH", dir)
	store := agentactivity.NewStore(t.TempDir())
	handler := New(Deps{AgentActivity: store})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := handler.receiveAgentHook(ctx, &receiveAgentHookInput{
			Agent: "claude", RuntimeSessionKey: "runtime", Body: agentactivity.HookEvent{
				SessionID: "session", CWD: dir, HookEventName: "PermissionRequest",
			},
		})
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(4 * time.Second):
			t.Log("hook did not finish during cleanup")
		}
	})
	require.Eventually(t, func() bool { _, err := os.Stat(marker); return err == nil }, time.Second, 10*time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.NoError(t, err)
		done <- err
	case <-time.After(500 * time.Millisecond):
		assert.Fail(t, "canceled hook did not release the checkout lookup")
	}
}
