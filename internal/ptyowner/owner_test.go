package ptyowner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	gopty "github.com/aymanbagabas/go-pty"
	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/ptysize"
)

func TestOwnerAttachInputAndReplay(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	if runtime.GOOS == "windows" {
		t.Skip("in-process PTY owner test requires a host PTY")
	}

	root := t.TempDir()
	ctx := t.Context()

	done := make(chan error, 1)
	go func() {
		done <- RunOwner(ctx, Options{
			Root:    root,
			Session: "kenn-forge-test",
			Cwd:     t.TempDir(),
			Command: []string{"sh", "-c", "printf ready; while IFS= read -r line; do echo got:$line; done"},
		})
	}()

	client := &Client{Root: root}
	waitOwnerReady(t, done, client, "kenn-forge-test")

	first, err := client.Attach(
		t.Context(), "kenn-forge-test",
		ptysize.Geometry{Cols: 120, Rows: 30},
	)
	require.NoError(err)
	defer first.Close()

	require.Contains(readUntil(t, first.Output, "ready"), "ready")
	require.NoError(first.Write([]byte("hello\n")))
	require.Contains(readUntil(t, first.Output, "got:hello"), "got:hello")
	first.Close()

	second, err := client.Attach(
		t.Context(), "kenn-forge-test",
		ptysize.Geometry{Cols: 100, Rows: 20},
	)
	require.NoError(err)
	defer second.Close()

	assert.Contains(readUntil(t, second.Output, "got:hello"), "got:hello")
	require.NoError(second.Resize(ptysize.Geometry{Cols: 90, Rows: 25}))
	require.NoError(client.Stop(t.Context(), "kenn-forge-test"))

	select {
	case err := <-done:
		require.NoError(err)
	case <-time.After(2 * time.Second):
		require.Fail("owner did not stop")
	}
}

func TestOwnerReportsStatusWhenTitleIsNotUTF8(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("in-process PTY owner test requires a host PTY")
	}
	const session = "latin1-title"
	root := t.TempDir()
	done := make(chan error, 1)
	go func() {
		done <- RunOwner(t.Context(), Options{
			Root: root, Session: session, Cwd: root,
			Command: []string{"sh", "-c", `IFS= read -r line; printf '\033]0;caf\351\007titled'; read -r line`},
		})
	}()
	client := &Client{Root: root}
	waitOwnerReady(t, done, client, session)
	attach, err := client.Attach(t.Context(), session, ptysize.Geometry{Cols: 80, Rows: 24})
	require.NoError(t, err)
	defer attach.Close()
	require.NoError(t, attach.Write([]byte("go\n")))
	readUntil(t, attach.Output, "titled")

	require.NoError(t, client.Ping(t.Context(), session))
	status, err := client.Snapshot(t.Context(), session)
	require.NoError(t, err)
	assert.Equal(t, "caf\uFFFD", status.Title)

	require.NoError(t, client.Stop(t.Context(), session))
	require.NoError(t, <-done)
}

func TestResizeOwnerPTYAppliesBrowserPixels(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("ConPTY accepts character geometry only")
	}
	require := require.New(t)
	assert := assert.New(t)
	ownerPTY, err := gopty.New()
	require.NoError(err)
	t.Cleanup(func() { _ = ownerPTY.Close() })

	require.NoError(resizeOwnerPTY(ownerPTY, ptysize.Geometry{
		Cols: 100, Rows: 40, PixelWidth: 875, PixelHeight: 740,
	}))
	unixPTY, ok := ownerPTY.(gopty.UnixPty)
	require.True(ok)
	actual, err := pty.GetsizeFull(unixPTY.Master())
	require.NoError(err)

	assert.Equal(&pty.Winsize{Cols: 100, Rows: 40, X: 875, Y: 740}, actual)
}

func TestOwnerStopWhileRunOwnerReturns(t *testing.T) {
	require := require.New(t)
	if runtime.GOOS == "windows" {
		t.Skip("in-process PTY owner test requires a host PTY")
	}

	root := t.TempDir()
	paths, err := NewSessionPaths(root, "kenn-forge-stop-race")
	require.NoError(err)
	done := make(chan error, 1)
	go func() {
		done <- RunOwner(t.Context(), Options{
			Root:    root,
			Session: "kenn-forge-stop-race",
			Cwd:     t.TempDir(),
			Command: []string{"sh", "-c", "while :; do sleep 0.05; done"},
		})
	}()

	client := &Client{Root: root}
	waitOwnerReady(t, done, client, "kenn-forge-stop-race")

	require.NoError(client.Stop(t.Context(), "kenn-forge-stop-race"))
	_, err = os.Stat(paths.Dir)
	require.True(os.IsNotExist(err))
	select {
	case err := <-done:
		require.NoError(err)
	case <-time.After(2 * time.Second):
		require.Fail("owner did not stop")
	}
}

// The next owner of a session uses the same paths. An owner that exits while a
// client starts the next one must not remove files the new owner created.
func TestOwnerKeepsItsFilesWhileAStartHoldsTheLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := &Client{Root: t.TempDir()}
		paths, err := NewSessionPaths(client.Root, "chat")
		require.NoError(t, err)
		if paths.SocketDir != "" {
			require.NoError(t, createPrivateSocketDir(paths.SocketDir))
			t.Cleanup(func() { removeSocketDir(paths) })
		}
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", paths.Socket)
		require.NoError(t, err)
		defer listener.Close()
		require.NoError(t, writeState(paths, ownerState{Addr: "unix://" + paths.Socket, Token: "token"}))
		unlock, err := acquireStartLock(t.Context(), paths)
		require.NoError(t, err)

		removed := make(chan error, 1)
		go func() { removed <- removeOwnerFiles(t.Context(), paths, listener) }()
		synctest.Wait()
		conn, _, err := client.connect(t.Context(), "chat")
		require.NoError(t, err, "the owner still answers while a start holds the lock")
		require.NoError(t, conn.Close())

		unlock()
		require.NoError(t, <-removed)
		assert.NoDirExists(t, paths.Dir)
		assert.NoFileExists(t, paths.Socket)
	})
}

func TestOwnerFullQueueClosesStreamWithoutInventingExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := &owner{
			processExited: make(chan struct{}),
			exitCode:      -1,
			subscribers:   make(map[*subscriber]struct{}),
		}
		server, client := net.Pipe()
		defer client.Close()
		go o.handleConn(server)
		require.NoError(t, json.NewEncoder(client).Encode(Request{Type: RequestAttach}))
		dec := json.NewDecoder(client)
		var ack Response
		require.NoError(t, dec.Decode(&ack))
		require.True(t, ack.OK)

		// The writer can take one chunk before it blocks on the unread pipe.
		for range 66 {
			o.broadcast([]byte("output"))
		}
		var last Response
		for {
			var frame Response
			err := dec.Decode(&frame)
			if err != nil {
				require.ErrorIs(t, err, io.EOF)
				break
			}
			last = frame
		}
		require.Equal(t, Response{Type: ResponseError, Error: "output queue full: 64 chunks queued"}, last)
		close(o.processExited)
		code, exited := o.exitCodeAfterOutputClose()
		require.True(t, exited)
		require.Equal(t, -1, code)
	})
}

func TestClientLogsWhyOwnerDroppedAttachment(t *testing.T) { //nolint:paralleltest // swaps slog.Default to capture logs
	for _, tc := range []struct {
		name     string
		frames   []Response
		warnings int
		wantErr  string
	}{
		{
			name: "dropped",
			frames: []Response{
				{Type: ResponseOutput, Output: []byte("typed-secret")},
				{Type: ResponseError, Error: "output queue full: 64 chunks queued"},
			},
			warnings: 1,
			wantErr:  "output queue full: 64 chunks queued",
		},
		{
			name: "process exit",
			frames: []Response{
				{Type: ResponseOutput, Output: []byte("typed-secret")},
				{Type: ResponseExit, OK: true, ExitCode: new(0)},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			client := &Client{Root: t.TempDir()}
			listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			t.Cleanup(func() { _ = listener.Close() })
			paths, err := NewSessionPaths(client.Root, "shell")
			require.NoError(t, err)
			require.NoError(t, writeState(paths, ownerState{Addr: "tcp://" + listener.Addr().String(), Token: "token"}))
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
				_, _ = bufio.NewReader(conn).ReadString('\n')
				enc := json.NewEncoder(conn)
				for _, frame := range append([]Response{{Type: ResponseOK, OK: true}}, tc.frames...) {
					assert.NoError(t, enc.Encode(frame))
				}
			}()

			attach, err := client.Attach(t.Context(), "shell", ptysize.Geometry{})
			require.NoError(t, err)
			t.Cleanup(attach.Close)
			<-attach.Done

			assert := assert.New(t)
			assert.Equal(tc.warnings, strings.Count(logs.String(), "level=WARN"), logs.String())
			assert.NotContains(logs.String(), "typed-secret")
			if tc.wantErr == "" {
				return
			}
			assert.Contains(logs.String(), "session=shell")
			assert.Contains(logs.String(), tc.wantErr)
			require.ErrorContains(t, attach.Err(), tc.wantErr)
		})
	}
}

func TestOwnerExitStatusAcrossPTYEOFOrderings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses Unix PTY signal semantics")
	}
	for _, tc := range []struct {
		name     string
		suffix   string
		delay    string
		command  []string
		exitCode int
	}{
		{name: "exit within grace window", suffix: "within-grace", delay: "10ms", exitCode: 7},
		// The descendant holds the PTY open until process status is available.
		{name: "exit before PTY EOF", suffix: "process-first", command: []string{"sh", "-c", "IFS= read -r line; sleep 1 & exit 9"}, exitCode: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			root := t.TempDir()
			session := "kenn-forge-pty-exit-" + tc.suffix
			command := tc.command
			if command == nil {
				t.Setenv("KENN_FORGE_PTYOWNER_CLOSE_PTY_HELPER", "1")
				t.Setenv("KENN_FORGE_PTYOWNER_CLOSE_PTY_DELAY", tc.delay)
				command = []string{os.Args[0], "-test.run=TestPtyOwnerClosePTYThenSleepHelperProcess", "--"}
			}
			done := make(chan error, 1)
			go func() {
				done <- RunOwner(t.Context(), Options{
					Root:    root,
					Session: session,
					Cwd:     t.TempDir(),
					Command: command,
				})
			}()

			client := &Client{Root: root}
			waitOwnerReady(t, done, client, session)

			attach, err := client.Attach(
				t.Context(), session,
				ptysize.Geometry{Cols: 120, Rows: 30},
			)
			require.NoError(err)
			defer attach.Close()

			require.NoError(attach.Write([]byte("exit\n")))

			select {
			case <-attach.Done:
			case <-time.After(5 * time.Second):
				require.Fail("attachment did not close promptly after PTY EOF")
			}
			require.Equal(tc.exitCode, attach.ExitCode())
			attach.Close()

			select {
			case err := <-done:
				require.NoError(err)
			case <-time.After(ownerFirstRequestTimeout + 3*time.Second):
				require.Fail("owner did not exit after helper sleep")
			}
		})
	}
}

func TestPtyOwnerClosePTYThenSleepHelperProcess(t *testing.T) {
	if os.Getenv("KENN_FORGE_PTYOWNER_CLOSE_PTY_HELPER") != "1" {
		return
	}
	delay, err := time.ParseDuration(os.Getenv("KENN_FORGE_PTYOWNER_CLOSE_PTY_DELAY"))
	require.NoError(t, err)
	_, err = bufio.NewReader(os.Stdin).ReadString('\n')
	require.NoError(t, err)
	ignorePtyOwnerHangupForTest()
	_ = os.Stdin.Close()
	_ = os.Stdout.Close()
	_ = os.Stderr.Close()
	time.Sleep(delay) //nolint:kennlint // sleeptest: exits within or beyond the owner grace window after PTY EOF
	os.Exit(7)
}

func TestOwnerPostExitAttachReplaysOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test fixture uses a Unix PTY shell")
	}
	require := require.New(t)
	root := t.TempDir()
	pidPath := filepath.Join(t.TempDir(), "pid")
	session := "kenn-forge-post-exit-replay"
	done := make(chan error, 1)
	ownerExited := make(chan struct{})
	go func() {
		done <- RunOwner(t.Context(), Options{
			Root:    root,
			Session: session,
			Cwd:     t.TempDir(),
			Command: []string{"sh", "-c", `printf '%s' "$$" > "$1"; printf ready; IFS= read -r line; printf final-output; exit 9`, "sh", pidPath},
			onExit:  func() { close(ownerExited) },
		})
	}()
	client := &Client{Root: root}
	waitOwnerReady(t, done, client, session)
	first, err := client.Attach(t.Context(), session, ptysize.Geometry{Cols: 120, Rows: 30})
	require.NoError(err)
	defer first.Close()
	require.Contains(readUntil(t, first.Output, "ready"), "ready")
	unixConn, ok := first.conn.(*net.UnixConn)
	require.True(ok)
	// Keep reads open so completion follows the owner's handling of the write-side EOF.
	require.NoError(unixConn.CloseWrite())
	select {
	case <-first.Done:
	case <-time.After(2 * time.Second):
		require.FailNow("owner did not complete the pre-exit detach")
	}
	first.Close()

	data, err := os.ReadFile(pidPath)
	require.NoError(err)
	pid, err := strconv.Atoi(string(data))
	require.NoError(err)
	process, err := os.FindProcess(pid)
	require.NoError(err)
	t.Cleanup(func() { _ = process.Release() })
	require.NoError(process.Signal(syscall.Signal(0)), "the child must remain alive until the attachment detaches")
	conn, state, err := client.connect(t.Context(), session)
	require.NoError(err)
	defer conn.Close()
	require.NoError(conn.SetDeadline(time.Now().Add(2 * time.Second)))
	require.NoError(json.NewEncoder(conn).Encode(Request{Type: RequestInput, Token: state.Token, Data: []byte("exit\n")}))
	var response Response
	require.NoError(json.NewDecoder(conn).Decode(&response))
	require.True(response.OK)
	require.NoError(conn.Close())
	select {
	case <-ownerExited:
	case <-time.After(2 * time.Second):
		require.FailNow("owner did not complete its exit transition before replay")
	}

	attach, err := client.Attach(t.Context(), session, ptysize.Geometry{Cols: 120, Rows: 30})
	require.NoError(err)
	defer attach.Close()
	require.Contains(readUntil(t, attach.Output, "final-output"), "final-output")
	select {
	case <-attach.Done:
	case <-time.After(2 * time.Second):
		require.FailNow("post-exit attachment did not receive exit")
	}
	require.Equal(9, attach.ExitCode())
	attach.Close()
	select {
	case err := <-done:
		require.NoError(err)
	case <-time.After(2 * time.Second):
		require.Fail("owner did not return after post-exit attachment completed")
	}
}

func TestOwnerNaturalExitRetentionWaitsForAttachmentCompletion(t *testing.T) {
	for _, tc := range []struct {
		name             string
		activeAtExit     bool
		alreadyCompleted bool
	}{
		{name: "active attachment at exit", activeAtExit: true},
		{name: "no active attachments at exit"},
		{name: "completion already signaled", activeAtExit: true, alreadyCompleted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				require := require.New(t)
				o := &owner{
					activeAttachmentsAtExit: tc.activeAtExit,
					exited:                  true,
					stopRequested:           make(chan struct{}),
					activeAttachmentsDone:   make(chan struct{}),
					postExitAttachmentDone:  make(chan struct{}),
				}
				if tc.activeAtExit {
					o.activeAttachments = 1
					if !tc.alreadyCompleted {
						close(o.postExitAttachmentDone)
					}
				}
				if tc.alreadyCompleted {
					o.endAttach(false)
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				done := make(chan error, 1)
				start := time.Now()
				go func() { done <- o.waitAfterNaturalExit(ctx, make(chan error)) }()
				synctest.Wait()

				if !tc.alreadyCompleted {
					select {
					case err := <-done:
						require.Failf("owner returned before attachment completion", "waitAfterNaturalExit returned %v", err)
					default:
					}
					if tc.activeAtExit {
						o.endAttach(false)
					} else {
						startedAfterExit := o.beginAttach()
						require.True(startedAfterExit)
						secondAfterExit := o.beginAttach()
						require.True(secondAfterExit)
						defer o.endAttach(secondAfterExit)
						o.endAttach(startedAfterExit)
						select {
						case <-o.activeAttachmentsDone:
							require.FailNow("the remaining late attachment must keep active completion open")
						default:
						}
					}
					synctest.Wait()
				}
				select {
				case err := <-done:
					require.NoError(err)
				default:
					require.Fail("owner did not return after the required attachment completed")
				}
				// The retention timer also returns nil, so attachment completion must consume no fake time.
				require.Zero(time.Since(start))
			})
		})
	}
}

func TestTerminalTitleParserTracksOSCSequences(t *testing.T) {
	assert := assert.New(t)
	var parser terminalTitleParser

	title, ok := parser.Update([]byte("before\x1b]0;busy title\x07after"))
	assert.True(ok)
	assert.Equal("busy title", title)

	title, ok = parser.Update([]byte("\x1b]2;split"))
	assert.False(ok)
	assert.Empty(title)

	title, ok = parser.Update([]byte(" title\x1b\\tail"))
	assert.True(ok)
	assert.Equal("split title", title)

	title, ok = parser.Update([]byte("\x1b"))
	assert.False(ok)
	assert.Empty(title)

	title, ok = parser.Update([]byte("]0;edge title\x07"))
	assert.True(ok)
	assert.Equal("edge title", title)
}

func TestOwnerRejectsOversizedUnauthenticatedRequest(t *testing.T) {
	require := require.New(t)
	if runtime.GOOS == "windows" {
		t.Skip("in-process PTY owner test requires a host PTY")
	}

	root := t.TempDir()
	session := "kenn-forge-oversized-request"
	done := make(chan error, 1)
	go func() {
		done <- RunOwner(t.Context(), Options{
			Root:    root,
			Session: session,
			Cwd:     t.TempDir(),
			Command: []string{"sh", "-c", "while :; do sleep 0.05; done"},
		})
	}()

	client := &Client{Root: root}
	require.Eventually(func() bool {
		return client.Ping(t.Context(), session) == nil
	}, 2*time.Second, 20*time.Millisecond)

	paths, err := NewSessionPaths(root, session)
	require.NoError(err)
	state, err := readState(paths)
	require.NoError(err)
	network, addr, err := ownerDialTarget(state.Addr)
	require.NoError(err)
	conn, err := net.Dial(network, addr)
	require.NoError(err)
	_, err = conn.Write([]byte(
		`{"type":"status","token":"wrong","data":"` +
			strings.Repeat("A", maxOwnerFirstRequestSize) +
			`"}` + "\n",
	))
	require.NoError(err)
	require.NoError(conn.SetReadDeadline(time.Now().Add(time.Second)))
	buf := make([]byte, 1)
	_, err = conn.Read(buf)
	require.Error(err)
	require.NoError(conn.Close())

	require.NoError(client.Ping(t.Context(), session))
	require.NoError(client.Stop(t.Context(), session))
	select {
	case err := <-done:
		require.NoError(err)
	case <-time.After(2 * time.Second):
		require.Fail("owner did not stop")
	}
}

func TestOwnerHelperEnvironmentStripsCredentials(t *testing.T) {
	out := ownerHelperEnvironment([]string{
		"PATH=/usr/bin",
		"KENN_FORGE_GITHUB_TOKEN=secret-1",
		"KENN_FORGE_ROBOREV_AUTH_KEY=secret-roborev",
		"GITHUB_TOKEN=secret-2",
		"GH_TOKEN_WORK=secret-3",
		"KATA_AUTH_TOKEN=secret-4",
		"KENN_FORGE_FORGEJO_TOKEN=secret-5",
		"GITLAB_TOKEN=secret-6",
		"MIDDLEMAN_GITEA_TOKEN=secret-7",
		"KEEP=value",
	})

	require.ElementsMatch(t, []string{
		"PATH=/usr/bin",
		"KEEP=value",
		"TERM=xterm-256color",
	}, out)
}

func TestClientOwnerHelperEnvironmentAppliesSessionEnvironmentPolicy(t *testing.T) {
	client := &Client{
		StripEnvVars: []string{"WORKSPACE_TOKEN"},
		ExtraEnv:     map[string]string{"KENN_FORGE_RUNTIME_SESSION_KEY": "runtime-1", "TERM": "xterm"},
	}
	out := client.ownerHelperEnvironment([]string{
		"PATH=/usr/bin",
		"WORKSPACE_TOKEN=secret",
		"KENN_FORGE_RUNTIME_SESSION_KEY=stale-runtime",
		"KEEP=value",
	})

	require.ElementsMatch(t, []string{
		"PATH=/usr/bin",
		"KEEP=value",
		"TERM=xterm",
		"KENN_FORGE_RUNTIME_SESSION_KEY=runtime-1",
	}, out)
}

func TestClientStopTreatsStaleOwnerStateAsAbsent(t *testing.T) {
	require := require.New(t)

	root := t.TempDir()
	paths, err := NewSessionPaths(root, "kenn-forge-stale")
	require.NoError(err)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	addr := listener.Addr().String()
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		_ = conn.Close()
	}()
	require.NoError(writeState(paths, ownerState{
		Session: "kenn-forge-stale",
		Addr:    addr,
		Token:   "token",
		Cwd:     t.TempDir(),
	}))

	err = (&Client{Root: root}).Stop(t.Context(), "kenn-forge-stale")

	require.NoError(err)
	<-accepted
	_, err = os.Stat(paths.Dir)
	require.True(os.IsNotExist(err))
}

func TestClientReportsDeadOwnerAsGone(t *testing.T) {
	for _, name := range []string{"state missing", "socket refuses", "socket missing", "socket directory missing", "closed during handshake"} {
		t.Run(name, func(t *testing.T) {
			require := require.New(t)
			root := t.TempDir()
			paths, err := NewSessionPaths(root, "kenn-forge-dead")
			require.NoError(err)
			if paths.SocketDir != "" {
				require.NoError(createPrivateSocketDir(paths.SocketDir))
				t.Cleanup(func() { removeSocketDir(paths) })
			}
			socket := paths.Socket
			switch name {
			case "socket refuses":
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
				require.NoError(err)
				// Leave the socket file a killed owner leaves behind.
				listener.SetUnlinkOnClose(false)
				require.NoError(listener.Close())
			case "socket directory missing":
				socket = filepath.Join(filepath.Dir(paths.Socket), "gone", "s")
			case "closed during handshake":
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
				require.NoError(err)
				done := make(chan struct{})
				go func() {
					defer close(done)
					for {
						conn, acceptErr := listener.Accept()
						if acceptErr != nil {
							return
						}
						_ = conn.Close()
					}
				}()
				t.Cleanup(func() {
					_ = listener.Close()
					<-done
				})
			}
			if name != "state missing" {
				require.NoError(writeState(paths, ownerState{
					Session: "kenn-forge-dead",
					Addr:    "unix://" + socket,
					Token:   "token",
					Cwd:     t.TempDir(),
				}))
			}

			_, err = (&Client{Root: root}).Attach(t.Context(), "kenn-forge-dead", ptysize.FallbackGeometry(80, 24))

			require.ErrorIs(err, ErrOwnerGone)
			_, err = (&Client{Root: root}).Snapshot(t.Context(), "kenn-forge-dead")
			require.ErrorIs(err, ErrOwnerGone)
			if name != "state missing" {
				require.FileExists(paths.StatePath)
			}
		})
	}
}

func TestClientEnsurePreservesStateOnContextCancellation(t *testing.T) {
	require := require.New(t)

	root := t.TempDir()
	paths, err := NewSessionPaths(root, "kenn-forge-canceled-ensure")
	require.NoError(err)
	require.NoError(writeState(paths, ownerState{
		Session: "kenn-forge-canceled-ensure",
		Addr:    "127.0.0.1:1",
		Token:   "token",
		Cwd:     t.TempDir(),
	}))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = (&Client{Root: root}).Ensure(ctx, "kenn-forge-canceled-ensure", t.TempDir())

	require.Error(err)
	_, err = os.Stat(paths.Dir)
	require.NoError(err)
}

func TestClientEnsureSerializesConcurrentStarts(t *testing.T) {
	require := require.New(t)
	if runtime.GOOS == "windows" {
		t.Skip("in-process PTY owner test requires a host PTY")
	}

	root := t.TempDir()
	dir := t.TempDir()
	record := filepath.Join(dir, "starts")
	stop := filepath.Join(dir, "stop")
	client := &Client{
		Root:      root,
		InProcess: true,
		Command: []string{
			"sh", "-c",
			"printf start >> \"$KENN_FORGE_START_RECORD\"; " +
				"while [ ! -f \"$KENN_FORGE_STOP_FILE\" ]; do sleep 0.05; done",
		},
	}
	t.Setenv("KENN_FORGE_START_RECORD", record)
	t.Setenv("KENN_FORGE_STOP_FILE", stop)
	t.Cleanup(func() {
		_ = os.WriteFile(stop, []byte("stop"), 0o644)
		_ = client.Stop(context.WithoutCancel(t.Context()), "kenn-forge-concurrent-ensure")
	})

	const callers = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Go(func() {
			<-start
			errs <- client.Ensure(
				t.Context(),
				"kenn-forge-concurrent-ensure",
				dir,
			)
		})
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(err)
	}

	require.Eventually(func() bool {
		data, err := os.ReadFile(record)
		return err == nil && string(data) == "start"
	}, 2*time.Second, 20*time.Millisecond)
}

func TestClientStopPreservesStateOnContextCancellation(t *testing.T) {
	require := require.New(t)

	root := t.TempDir()
	paths, err := NewSessionPaths(root, "kenn-forge-canceled-stop")
	require.NoError(err)
	require.NoError(writeState(paths, ownerState{
		Session: "kenn-forge-canceled-stop",
		Addr:    "127.0.0.1:1",
		Token:   "token",
		Cwd:     t.TempDir(),
	}))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = (&Client{Root: root}).Stop(ctx, "kenn-forge-canceled-stop")

	require.Error(err)
	_, err = os.Stat(paths.Dir)
	require.NoError(err)
}

func TestClientPingHonorsContextAfterConnect(t *testing.T) {
	require := require.New(t)

	root := t.TempDir()
	paths, err := NewSessionPaths(root, "kenn-forge-silent-owner")
	require.NoError(err)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(err)
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			accepted <- conn
		}
	}()
	require.NoError(writeState(paths, ownerState{
		Session: "kenn-forge-silent-owner",
		Addr:    listener.Addr().String(),
		Token:   "token",
		Cwd:     t.TempDir(),
	}))

	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 50*time.Millisecond) //nolint:kennlint // deadlinetest: the deadline is the expected result; the silent owner never answers, so only the context ends Ping
	defer cancel()
	err = (&Client{Root: root}).Ping(ctx, "kenn-forge-silent-owner")

	require.Error(err)
	select {
	case conn := <-accepted:
		_ = conn.Close()
	default:
	}
}

// The detached helper is told which configured variables to keep after it
// strips credentials; their values travel in its environment, not argv.
func TestClientOwnerCommandNamesConfiguredVariables(t *testing.T) {
	client := &Client{Root: "/tmp/owner-root", ExtraEnv: map[string]string{"MODE": "full", "GITHUB_TOKEN": "configured"}}
	_, args := client.ownerCommand("/tmp/kenn-forge", "s1", "/tmp/worktree", `["sh"]`)
	assert.Equal(t, []string{"-keep-env", "GITHUB_TOKEN,MODE"}, args[len(args)-2:])
	assert.NotContains(t, strings.Join(args, " "), "configured")
}

func TestClientOwnerCommandUsesExternalManagerDirectly(t *testing.T) {
	assert := assert.New(t)

	client := &Client{
		Root:        "/tmp/owner-root",
		ExeArgs:     []string{"kept"},
		ManagerPath: "/tmp/kenn-forge-pty-manager",
	}

	exe, args := client.ownerCommand(
		"/tmp/kenn-forge",
		"kenn-forge-test",
		"/tmp/worktree",
		`["sh"]`,
	)

	assert.Equal("/tmp/kenn-forge-pty-manager", exe)
	assert.Equal([]string{
		"kept",
		"-root", "/tmp/owner-root",
		"-session", "kenn-forge-test",
		"-cwd", "/tmp/worktree",
		"-command-json", `["sh"]`,
	}, args)
}

func TestOwnerDialTargetParsesTransportAddresses(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		wantNetwork string
		wantAddr    string
		wantErr     string
	}{
		{
			name:        "legacy tcp",
			raw:         "127.0.0.1:1234",
			wantNetwork: "tcp",
			wantAddr:    "127.0.0.1:1234",
		},
		{
			name:        "explicit tcp",
			raw:         "tcp://127.0.0.1:1234",
			wantNetwork: "tcp",
			wantAddr:    "127.0.0.1:1234",
		},
		{
			name:        "unix",
			raw:         "unix:///tmp/forge.sock",
			wantNetwork: "unix",
			wantAddr:    "/tmp/forge.sock",
		},
		{
			name:    "unsupported scheme",
			raw:     "npipe://kenn-forge/test",
			wantErr: "unsupported pty owner address scheme",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			network, addr, err := ownerDialTarget(tt.raw)
			if tt.wantErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert := assert.New(t)
			assert.Equal(tt.wantNetwork, network)
			assert.Equal(tt.wantAddr, addr)
		})
	}
}

func TestOwnerShellTerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test requires a POSIX shell")
	}
	t.Setenv("TERM", "")
	for _, tc := range []struct {
		name  string
		extra map[string]string
		want  string
	}{
		{name: "default", want: "xterm-256color"},
		{name: "configured", extra: map[string]string{"TERM": "xterm"}, want: "xterm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &Client{Root: t.TempDir(), InProcess: true, ExtraEnv: tc.extra, Command: []string{"/bin/sh", "-c", `printf 'term=[%s]\n' "$TERM"; clear; printf 'clear-status=[%s] finished\n' "$?"; read line`}}
			session := "shell-term"
			require.NoError(t, client.Ensure(t.Context(), session, t.TempDir()))
			t.Cleanup(func() { _ = client.Stop(context.WithoutCancel(t.Context()), session) })
			attachment, err := client.Attach(t.Context(), session, ptysize.Geometry{Cols: 120, Rows: 30})
			require.NoError(t, err)
			t.Cleanup(attachment.Close)
			output := readUntil(t, attachment.Output, "finished")
			assert.Contains(t, output, "term=["+tc.want+"]")
			assert.Contains(t, output, "clear-status=[0]")
		})
	}
}

func TestClientEnsuresExternalManager(t *testing.T) {
	require := require.New(t)
	managerPath := os.Getenv("KENN_FORGE_PTY_MANAGER_TEST")
	if managerPath == "" {
		t.Skip("set KENN_FORGE_PTY_MANAGER_TEST to an external pty manager binary")
	}

	root := t.TempDir()
	client := &Client{
		Root:        root,
		ManagerPath: managerPath,
		Command: []string{
			"sh", "-c",
			"printf ready; while IFS= read -r line; do echo got:$line; done",
		},
	}

	require.NoError(client.Ensure(t.Context(), "kenn-forge-rust-test", t.TempDir()))
	t.Cleanup(func() {
		_ = client.Stop(context.WithoutCancel(t.Context()), "kenn-forge-rust-test")
	})

	attachment, err := client.Attach(
		t.Context(), "kenn-forge-rust-test",
		ptysize.Geometry{Cols: 120, Rows: 30},
	)
	require.NoError(err)
	defer attachment.Close()

	require.Contains(readUntil(t, attachment.Output, "ready"), "ready")
	require.NoError(attachment.Write([]byte("hello\r")))
	require.Contains(readUntil(t, attachment.Output, "got:hello"), "got:hello")
}

func TestClientEnsuresExternalManagerWithPowerShell(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("PowerShell PTY manager startup coverage is Windows-specific")
	}
	require := require.New(t)
	managerPath := os.Getenv("KENN_FORGE_PTY_MANAGER_TEST")
	if managerPath == "" {
		t.Skip("set KENN_FORGE_PTY_MANAGER_TEST to an external pty manager binary")
	}

	root := filepath.Join(t.TempDir(), strings.Repeat("long-owner-root-", 8))
	require.NoError(os.MkdirAll(root, 0o755))
	client := &Client{
		Root:        root,
		ManagerPath: managerPath,
		Command: []string{
			"powershell.exe", "-NoLogo", "-NoProfile", "-WindowStyle", "Hidden", "-NoExit",
		},
	}

	require.NoError(client.Ensure(t.Context(), "kenn-forge-powershell-test", t.TempDir()))
	t.Cleanup(func() {
		_ = client.Stop(context.WithoutCancel(t.Context()), "kenn-forge-powershell-test")
	})

	attachment, err := client.Attach(
		t.Context(), "kenn-forge-powershell-test",
		ptysize.Geometry{Cols: 120, Rows: 30},
	)
	require.NoError(err)
	defer attachment.Close()

	require.NoError(attachment.Write([]byte("Write-Output powershell-ready\r")))
	require.Contains(readUntil(t, attachment.Output, "powershell-ready"), "powershell-ready")
}

func TestClientEnsuresExternalManagerWithGoTestHelper(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows ConPTY coverage for Go test helpers")
	}
	require := require.New(t)
	managerPath := os.Getenv("KENN_FORGE_PTY_MANAGER_TEST")
	if managerPath == "" {
		t.Skip("set KENN_FORGE_PTY_MANAGER_TEST to an external pty manager binary")
	}
	t.Setenv("KENN_FORGE_PTYOWNER_TEST_HELPER", "1")

	root := filepath.Join(t.TempDir(), strings.Repeat("long-owner-root-", 8))
	require.NoError(os.MkdirAll(root, 0o755))
	client := &Client{
		Root:        root,
		ManagerPath: managerPath,
		Command: []string{
			os.Args[0],
			"-test.run=TestPtyOwnerEchoHelperProcess",
			"--",
			"echo",
		},
	}

	require.NoError(client.Ensure(t.Context(), "kenn-forge-go-helper-test", t.TempDir()))
	t.Cleanup(func() {
		_ = client.Stop(context.WithoutCancel(t.Context()), "kenn-forge-go-helper-test")
	})

	attachment, err := client.Attach(
		t.Context(), "kenn-forge-go-helper-test",
		ptysize.Geometry{Cols: 120, Rows: 30},
	)
	require.NoError(err)
	defer attachment.Close()

	require.NoError(attachment.Write([]byte("ping\r")))
	require.Contains(readUntil(t, attachment.Output, "echo:ping"), "echo:ping")
}

func TestBoundedOutputBufferRetainsTail(t *testing.T) {
	assert := assert.New(t)
	buf := newBoundedOutputBuffer(8)
	assert.Nil(buf.Bytes())

	n, err := buf.Write([]byte("hello "))
	require.NoError(t, err)
	assert.Equal(6, n)
	n, err = buf.Write([]byte("world"))
	require.NoError(t, err)
	assert.Equal(5, n)

	assert.Equal("lo world", buf.String())
	assert.Equal([]byte("lo world"), buf.Bytes())
	n, err = buf.Write([]byte("1234567"))
	require.NoError(t, err)
	assert.Equal(7, n)
	assert.Equal("d1234567", buf.String())
	assert.Equal([]byte("d1234567"), buf.Bytes())
	replay := buf.Bytes()
	n, err = buf.Write([]byte("890abcdef"))
	require.NoError(t, err)
	assert.Equal(9, n)
	assert.Equal([]byte("d1234567"), replay)
}

func TestPtyOwnerEchoHelperProcess(t *testing.T) {
	if os.Getenv("KENN_FORGE_PTYOWNER_TEST_HELPER") != "1" {
		return
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err == nil {
		fmt.Print("echo:" + line)
	}
	blockPtyOwnerTestHelper()
}

func blockPtyOwnerTestHelper() {
	for {
		time.Sleep(time.Hour) //nolint:kennlint // sleeptest: keeps the PTY helper subprocess alive until owner cleanup
	}
}

func TestExternalManagerAttachmentWritesUseAttachConnection(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	if runtime.GOOS == "windows" {
		t.Skip("external pty manager uses Unix sockets")
	}

	root := t.TempDir()
	session := "kenn-forge-rust-attach"
	paths, err := NewSessionPaths(root, session)
	require.NoError(err)
	require.NoError(createPrivateDir(paths.Dir))
	if paths.SocketDir != "" {
		require.NoError(createPrivateSocketDir(paths.SocketDir))
		t.Cleanup(func() { removeSocketDir(paths) })
	}

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", paths.Socket)
	require.NoError(err)
	defer listener.Close()

	token := "attach-token"
	require.NoError(writeState(paths, ownerState{
		Session: session,
		Addr:    "unix://" + paths.Socket,
		Token:   token,
		Cwd:     t.TempDir(),
		PID:     os.Getpid(),
	}))

	requests := make(chan Request, 2)
	connections := make(chan struct{}, 2)
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			connections <- struct{}{}
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				var req Request
				if decodeErr := json.NewDecoder(reader).Decode(&req); decodeErr != nil {
					return
				}
				requests <- req
				_, _ = conn.Write([]byte(`{"type":"ok","ok":true}` + "\n"))
				if req.Type != RequestAttach {
					return
				}
				_ = conn.SetReadDeadline(time.Now().Add(time.Second))
				var next Request
				if decodeErr := json.NewDecoder(reader).Decode(&next); decodeErr == nil {
					requests <- next
				}
			}(conn)
		}
	}()

	client := &Client{
		Root:        root,
		ManagerPath: "/tmp/kenn-forge-pty-manager",
	}
	attachment, err := client.Attach(
		t.Context(), session,
		ptysize.Geometry{Cols: 120, Rows: 30},
	)
	require.NoError(err)
	defer attachment.Close()
	require.NoError(attachment.Write([]byte("hello")))

	require.Eventually(func() bool { return len(requests) == 2 }, time.Second, 10*time.Millisecond)
	first := <-requests
	second := <-requests
	assert.Equal(RequestAttach, first.Type)
	assert.Equal(token, first.Token)
	assert.Equal(RequestInput, second.Type)
	assert.Equal(token, second.Token)
	assert.Equal([]byte("hello"), second.Data)
	assert.Len(connections, 1)
}

func readUntil(t *testing.T, output <-chan []byte, needle string) string {
	t.Helper()

	deadline := time.After(2 * time.Second)
	var builder strings.Builder
	for {
		select {
		case chunk, ok := <-output:
			if !ok {
				return builder.String()
			}
			builder.Write(chunk)
			if strings.Contains(builder.String(), needle) {
				return builder.String()
			}
		case <-deadline:
			require.New(t).Failf(
				"timed out waiting for output",
				"wanted %q in %q", needle, builder.String(),
			)
		}
	}
}

func waitOwnerReady(
	t *testing.T,
	done <-chan error,
	client *Client,
	session string,
) {
	t.Helper()

	deadline := time.After(2 * time.Second)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		if err := client.Ping(t.Context(), session); err == nil {
			return
		} else {
			lastErr = err
		}
		select {
		case err := <-done:
			require.New(t).NoError(err)
			require.New(t).Fail("owner exited before it became ready")
		case <-tick.C:
		case <-deadline:
			require.New(t).NoError(lastErr)
			require.New(t).Fail("owner did not become ready")
		}
	}
}
