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

func temporaryStatus(status int) bool {
	return status >= 500 || status == http.StatusTooManyRequests || status == http.StatusRequestTimeout
}

func follow(ctx context.Context, client *apiclient.Client, refresh func(context.Context, string) error) error {
	stream, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(3*refreshInterval, cancel)
	defer idle.Stop()
	// A restarted daemon can reuse our last event ID during this read.
	// Sending it as a cursor would let the hub suppress the new invalidation.
	// A fresh subscription also avoids replaying a malformed frame forever.
	response, err := client.HTTP.StreamEventsRaw(stream, client.Transport, &generated.StreamEventsRequestOptions{})
	if err != nil {
		return ErrDisconnected
	}
	defer response.Body.Close()
	if status := response.StatusCode; status != http.StatusOK {
		if temporaryStatus(status) {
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
	go func(body io.Reader) {
		defer close(done)
		defer close(pending)
		readErr = readStream(body, pending, idle)
	}(response.Body)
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
			next = hint{}
		case h, ok := <-pending:
			if !ok {
				return readErr
			}
			next = h
		}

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
}

type hint struct {
	stale bool
}

// readStream only accepts Forge's id/event/JSON data frames. A single
// pending hint preserves a resync request across a burst of changes.
func readStream(body io.Reader, pending chan hint, idle *time.Timer) error {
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
		h := hint{stale: event == "reconnect.stale"}
		kind := event
		id, event, data = "", "", ""
		switch kind {
		case "reconnect.stale", "workspace_status", "agent_activity_changed",
			"workspace_pr_associated", "workspace_pushed_head_changed", "data_changed",
			"pr_ci_refreshed", "pr_detail_refreshed":
		default:
			continue
		}
		select {
		case previous := <-pending:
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
