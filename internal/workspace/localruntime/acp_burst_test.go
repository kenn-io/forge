package localruntime

import (
	"encoding/json/v2"
	"io"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/stretchr/testify/require"
)

func TestACPOutputBurst(t *testing.T) {
	conn, peer := net.Pipe()
	defer peer.Close()
	a := newACP(conn, conn, nil)
	a.sessionID = "session"
	acpToolCall(t, a, "cmd", acpsdk.ToolCallStatusInProgress)
	a.openWithQueueLimit(3)
	const count = 5
	data := "output\n"
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": acpsdk.SessionNotification{SessionId: "session", Update: commandOutputDelta(data)}})
	require.NoError(t, err)
	line = append(line, '\n')
	go func() {
		for range count {
			if _, err := peer.Write(line); err != nil {
				return
			}
		}
	}()
	var size int
	require.Eventually(t, func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		if tc := a.state.Messages[0].ToolContent; len(tc) > 0 {
			size = len(tc[0].Output)
		}
		return a.stopped || size == count*len(data)
	}, 30*time.Second, 20*time.Millisecond)
	require.Equal(t, count*len(data), size)
}

func TestACPOutputBurstWaitsForDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newACPLineLimitReader(strings.NewReader("first\nsecond\nthird\n"))
		r.queueLimit = 3
		r.marker = "_drain"
		r.drained = make(chan struct{}, 1)
		lines := make(chan string, 4)
		go func() {
			buf := make([]byte, 128)
			for range 4 {
				n, err := r.Read(buf)
				if err != nil {
					return
				}
				lines <- string(buf[:n])
			}
		}()
		synctest.Wait()
		require.Len(t, lines, 3)
		require.Equal(t, "first\n", <-lines)
		require.Equal(t, "second\n", <-lines)
		require.Contains(t, <-lines, "_drain")
		r.drained <- struct{}{}
		synctest.Wait()
		require.Len(t, lines, 1)
		require.Equal(t, "third\n", <-lines)
	})
}

func TestACPStopPausedReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		a := newACP(conn, conn, nil)
		a.input = newACPLineLimitReader(conn)
		a.input.marker = "_drain"
		a.input.stop = make(chan struct{})
		a.input.lines = a.input.queueLimit
		var readErr error
		go func() {
			defer close(a.done)
			_, readErr = a.input.Read(make([]byte, 1))
		}()
		synctest.Wait()
		require.NoError(t, a.Stop(t.Context()))
		require.ErrorIs(t, readErr, io.EOF)
	})
}
