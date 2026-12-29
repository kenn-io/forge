package relaycli

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"go.kenn.io/forge/internal/testutil/secrettest"

	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/activityrelay"
)

func TestShutdownEndsOpenSubscriptionsPromptly(t *testing.T) {
	require := require.New(t)
	t.Parallel()
	dir := secrettest.Dir(t)
	secret := filepath.Join(dir, "team")
	require.NoError(os.WriteFile(secret, []byte("fixture-secret"), 0o600))
	config := filepath.Join(dir, "relay.toml")
	require.NoError(os.WriteFile(config, fmt.Appendf(nil,
		"webhook_listen = %q\nfeed_listen = %q\n[sources.team]\nsecret_file = %q\nrepository_ids = [1]\n",
		"127.0.0.1:0", "127.0.0.1:0", secret), 0o600))
	// The subscriber keeps its own live context so only the relay's shutdown
	// can end the stream; sharing one context would let the client close it.
	relayCtx, cancel := context.WithCancel(t.Context())
	readyReader, readyWriter := io.Pipe()
	finished := make(chan error, 1)
	go func() { finished <- run(relayCtx, config, readyWriter, new(activityrelay.Broadcaster)) }()
	var addresses struct {
		Feed string `json:"feed"`
	}
	scanner := bufio.NewScanner(readyReader)
	require.True(scanner.Scan())
	require.NoError(json.Unmarshal(scanner.Bytes(), &addresses))
	stream, err := activityrelay.Open(t.Context(), &http.Client{}, "http://"+addresses.Feed)
	require.NoError(err)
	readErr := make(chan error, 1)
	go func() { readErr <- stream.Read(func(activityrelay.Hint) {}) }()
	cancel()
	select {
	case err := <-finished:
		// run bounds HTTP drain to 10s and returns an error on timeout, so a nil
		// error here proves shutdown ended the open subscription cleanly.
		require.NoError(err, "a routine stop must not report a shutdown timeout")
	case <-time.After(15 * time.Second):
		require.FailNow("relay did not stop while a subscription was open")
	}
	select {
	case err := <-readErr:
		require.Error(err, "the subscriber must observe the closed stream")
	case <-time.After(15 * time.Second):
		require.FailNow("subscriber read did not end after shutdown")
	}
	require.NoError(stream.Close())
}

func TestRunRejectsReadableSecretFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not restrict access on Windows")
	}
	require := require.New(t)
	dir := secrettest.Dir(t)
	secret := filepath.Join(dir, "team")
	require.NoError(os.WriteFile(secret, []byte("fixture-secret"), 0o600))
	require.NoError(os.Chmod(secret, 0o644))
	config := filepath.Join(dir, "relay.toml")
	require.NoError(os.WriteFile(config, fmt.Appendf(nil,
		"[sources.team]\nsecret_file = %q\nrepository_ids = [1]\n", secret), 0o600))

	// Cancelled so that run returns, rather than serves, if it accepts the file.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := run(ctx, config, io.Discard, new(activityrelay.Broadcaster))
	require.ErrorContains(err, `could not read source "team" verification credential: secretref`)
	require.NotContains(err.Error(), secret)
}
