package localruntime

import (
	"bufio"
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
	a.open()
	const count = 2000
	data := strings.Repeat("x", 8191) + "\n"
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

func TestACPStopPausedReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		defer peer.Close()
		a := newACP(conn, conn, nil)
		a.input = newACPLineLimitReader(conn)
		a.input.marker = "_drain"
		a.input.stop = make(chan struct{})
		a.input.lines = 1024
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

func TestACPHostSlowOwner(t *testing.T) {
	slow, s := net.Pipe()
	defer slow.Close()
	fast, f := net.Pipe()
	defer fast.Close()
	h := &acpHost{sessions: map[string]*acpHostOwner{"slow": {conn: s}, "fast": {conn: f}}}
	r, w := io.Pipe()
	defer w.Close()
	go h.readAgent(bufio.NewReader(r))
	line := func(id string) string {
		return `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"` + id + `"}}` + "\n"
	}
	go io.WriteString(w, line("slow")+line("fast"))
	require.NoError(t, fast.SetReadDeadline(time.Now().Add(3*time.Second)))
	got, err := bufio.NewReader(fast).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, line("fast"), got)
}
