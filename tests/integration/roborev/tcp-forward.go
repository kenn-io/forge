// Command tcp-forward runs its arguments as a child process and forwards
// 0.0.0.0:7373 to the child's loopback listener on 127.0.0.1:7374. As the
// container's first process, it passes stop signals to the child and exits with
// the child's status. "tcp-forward healthcheck" checks the forwarded API.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		log.Print(err)
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: tcp-forward COMMAND [ARG...] | tcp-forward healthcheck")
	}
	if args[0] == "healthcheck" {
		return checkHealth(ctx)
	}

	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "0.0.0.0:7373")
	if err != nil {
		return err
	}
	defer listener.Close()
	go serve(ctx, listener)

	//nolint:forbidigo // The image builds this file by itself, for Linux only.
	child := exec.CommandContext(ctx, args[0], args[1:]...)
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	child.Cancel = func() error { return child.Process.Signal(syscall.SIGTERM) }
	err = child.Run()
	if ctx.Err() != nil && child.ProcessState != nil && child.ProcessState.Success() {
		return nil
	}
	return err
}

func checkHealth(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:7373/api/status", nil)
	if err != nil {
		return err
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET /api/status returned %s", resp.Status)
	}
	return nil
}

func serve(ctx context.Context, listener net.Listener) {
	for {
		client, err := listener.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			log.Printf("accept connection: %v", err)
			continue
		}
		go forward(ctx, client)
	}
}

func forward(ctx context.Context, client net.Conn) {
	defer client.Close()

	server, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", "127.0.0.1:7374")
	if err != nil {
		log.Printf("connect to Roborev: %v", err)
		return
	}
	defer server.Close()

	done := make(chan struct{}, 2)
	go copyConnection(server, client, done)
	go copyConnection(client, server, done)
	<-done
}

func copyConnection(dst, src net.Conn, done chan<- struct{}) {
	_, _ = io.Copy(dst, src)
	if tcp, ok := dst.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}
	done <- struct{}{}
}
