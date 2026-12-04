//go:build !windows

package workspaceapi

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/agentactivity"
	"go.kenn.io/kit/stacktest"
	"golang.org/x/sys/unix"
)

func TestAgentHookCancelStopsCheckoutLookup(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	gate := filepath.Join(dir, "gate")
	require.NoError(t, unix.Mkfifo(gate, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\ncase \"$*\" in *rev-parse*) echo $$ > \"$LOOKUP_MARKER\"; exec /bin/cat \"$LOOKUP_GATE\" ;; esac\n"), 0o755))
	t.Setenv("LOOKUP_MARKER", marker)
	t.Setenv("LOOKUP_GATE", gate)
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
			return
		default:
		}
		if data, err := os.ReadFile(marker); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				if process, err := os.FindProcess(pid); err == nil {
					_ = process.Kill()
				}
			}
		}
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			stacktest.Dump(t)
			t.Log("hook did not finish during cleanup")
		}
	})
	require.Eventually(t, func() bool { data, err := os.ReadFile(marker); return err == nil && len(data) > 0 }, 30*time.Second, 10*time.Millisecond)
	cancel()
	select {
	case err := <-done:
		done <- err
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		stacktest.Dump(t)
		require.FailNow(t, "canceled hook did not finish")
	}
}
