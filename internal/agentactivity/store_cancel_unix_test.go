//go:build !windows

package agentactivity

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/stacktest"
	"golang.org/x/sys/unix"
)

func TestHandleEventCancellation(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	gate := filepath.Join(dir, "gate")
	require.NoError(t, unix.Mkfifo(gate, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "git"), []byte("#!/bin/sh\necho ready > \"$LOOKUP_MARKER\"\nexec /bin/cat \"$LOOKUP_GATE\"\n"), 0o755))
	t.Setenv("LOOKUP_MARKER", marker)
	t.Setenv("LOOKUP_GATE", gate)
	t.Setenv("PATH", dir)
	store := NewStore(t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var lookupErr error
	go func() {
		defer close(done)
		lookupErr = store.HandleEvent(ctx, "claude", &HookEvent{SessionID: "first", CWD: dir, HookEventName: "PermissionRequest"}, "runtime")
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			stacktest.Dump(t)
		}
	})
	require.Eventually(t, func() bool { _, err := os.Stat(marker); return err == nil }, 30*time.Second, 10*time.Millisecond)

	waitCtx, cancelWait := context.WithCancel(t.Context())
	cancelWait()
	err := store.HandleEvent(waitCtx, "claude", &HookEvent{SessionID: "second", CWD: dir, HookEventName: "PermissionRequest"}, "runtime")
	assert.ErrorIs(t, err, context.Canceled)

	cancel()
	select {
	case <-done:
		assert.ErrorIs(t, lookupErr, context.Canceled)
	case <-time.After(30 * time.Second):
		stacktest.Dump(t)
		require.FailNow(t, "canceled checkout lookup did not return")
	}
	assert.Empty(t, store.LiveReportsForWorkspace(dir, []string{"runtime"}))
}
