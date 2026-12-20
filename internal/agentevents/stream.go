package agentevents

import (
	"bufio"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
)

const refreshInterval = 30 * time.Second

var errFrame = errors.New("invalid agent event stream frame")

func follow(ctx context.Context, client *apiclient.Client, cursor *uint64, refresh func(context.Context, string) error) error {
	stream, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(3*refreshInterval, cancel)
	defer idle.Stop()
	response, err := client.HTTP.StreamEventsRaw(stream, client.Transport, &generated.StreamEventsRequestOptions{}, func(_ context.Context, req *http.Request) error {
		if *cursor > 0 {
			req.Header.Set("Last-Event-ID", strconv.FormatUint(*cursor, 10))
		}
		return nil
	})
	if err != nil {
		return ErrDisconnected
	}
	defer response.Body.Close()
	if status := response.StatusCode; status != http.StatusOK {
		if status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout {
			return ErrDisconnected
		}
		return fmt.Errorf("cannot subscribe to agent events (HTTP %d)", status)
	}
	media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || media != "text/event-stream" {
		return errors.New("expected an event stream")
	}
	// The server subscribes before flushing headers. Drain invalidations
	// during every read, including the first and every reconnect snapshot.
	pending := make(chan hint, 1)
	done := make(chan struct{})
	var readErr error
	start := *cursor
	go func() {
		defer close(done)
		defer close(pending)
		readErr = readStream(response.Body, start, pending, idle)
	}()
	defer func() { cancel(); <-done }()
	if err := refresh(stream, "open"); err != nil {
		if stream.Err() != nil {
			return ErrDisconnected
		}
		return err
	}
	tick := time.NewTicker(refreshInterval)
	defer tick.Stop()
	for {
		var next hint
		select {
		case <-stream.Done():
			return ErrDisconnected
		case <-tick.C:
			next = hint{id: *cursor, refresh: true}
		case h, ok := <-pending:
			if !ok {
				return readErr
			}
			next = h
		}
		if next.refresh {
			reason := "change"
			if next.stale {
				reason = "resync"
			}
			if err := refresh(stream, reason); err != nil {
				if stream.Err() != nil {
					return ErrDisconnected
				}
				return err
			}
		}
		*cursor = next.id
	}
}

type hint struct {
	id             uint64
	stale, refresh bool
}

// readStream only accepts Forge's id/event/JSON data frames. A single
// pending hint carries the most recent ID and all unhandled invalidations.
func readStream(body io.Reader, last uint64, pending chan hint, idle *time.Timer) error {
	const maxFrame = 1 << 20
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), maxFrame)
	var id, event, data string
	size := 0
	for scanner.Scan() {
		line := scanner.Text()
		size += len(line) + 1
		if size > maxFrame {
			return errFrame
		}
		if line != "" {
			if strings.HasPrefix(line, ":") {
				continue
			}
			field, value, found := strings.Cut(line, ":")
			if !found {
				return errFrame
			}
			value = strings.TrimPrefix(value, " ")
			switch field {
			case "id":
				id = value
			case "event":
				event = value
			case "data":
				data = value
			}
			continue
		}
		idle.Reset(3 * refreshInterval)
		size = 0
		if id == "" && event == "" && data == "" {
			continue
		}
		n, err := strconv.ParseUint(id, 10, 64)
		if err != nil || n == 0 || event == "" || !jsontext.Value(data).IsValid() {
			return errFrame
		}
		h := hint{id: n, stale: event == "reconnect.stale"}
		switch event {
		case "reconnect.stale", "workspace_status", "agent_activity_changed":
			h.refresh = true
		}
		id, event, data = "", "", ""
		if !h.stale && n <= last {
			continue
		}
		last = n
		select {
		case previous := <-pending:
			h.refresh = h.refresh || previous.refresh
			h.stale = h.stale || previous.stale
		default:
		}
		pending <- h
	}
	if size != 0 || errors.Is(scanner.Err(), bufio.ErrTooLong) {
		return errFrame
	}
	return ErrDisconnected
}
