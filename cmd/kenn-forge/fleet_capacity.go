package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonclient"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/fleet"
)

const capacityStaleAfter = 30 * time.Second

type capacityReport struct {
	ReadAt              time.Time      `json:"readAt"`
	IncludePeers        bool           `json:"includePeers"`
	AggregateIncomplete bool           `json:"aggregateIncomplete"`
	Hosts               []capacityHost `json:"hosts"`
}

type capacityHost struct {
	NodeID                string           `json:"nodeID"`
	Kind                  string           `json:"kind"`
	FederationRole        string           `json:"federationRole"`
	Platform              string           `json:"platform"`
	Reachable             bool             `json:"reachable"`
	TerminalBackend       string           `json:"terminalBackend"`
	OperationAvailability map[string]*bool `json:"operationAvailability"`
	Workload              *visibleWorkload `json:"workload"`
	Reason                string           `json:"reason,omitempty"`
	TmuxPolledAt          *time.Time       `json:"tmuxPolledAt"`
	TmuxState             string           `json:"tmuxState"`
}

type visibleWorkload struct {
	Running  int `json:"running"`
	Starting int `json:"starting"`
	Other    int `json:"other"`
}

func newFleetCapacityCommand(options fleetCLIOptions) *cobra.Command {
	var path string
	var timeout time.Duration
	var peers, asJSON bool
	cmd := &cobra.Command{
		Use: "capacity", Short: "Show visible workloads and operation availability", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			report, err := readCapacity(cmd.Context(), path, timeout, peers)
			if err != nil {
				return err
			}
			return writeCapacity(options.Stdout, report, asJSON)
		},
	}
	cmd.Flags().StringVar(&path, "config", config.DefaultConfigPath(), "Path to the Forge config")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "Snapshot request timeout")
	cmd.Flags().BoolVar(&peers, "include-peers", false, "Include peers visible to this daemon")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return cmd
}

func readCapacity(ctx context.Context, path string, timeout time.Duration, peers bool) (capacityReport, error) {
	daemon, err := daemonclient.Discover(path, timeout)
	if err != nil {
		return capacityReport{}, errors.New("fleet capacity: daemon discovery failed")
	}
	daemon.Client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client, err := apiclient.NewWithHTTPClient(daemon.BaseURL, daemon.Client)
	if err != nil {
		return capacityReport{}, errors.New("fleet capacity: invalid daemon address")
	}
	query := &generated.GetSnapshotQuery{}
	if peers {
		query.IncludePeers = &peers
	}
	resp, err := client.HTTP.GetSnapshotWithResponse(ctx, &generated.GetSnapshotRequestOptions{Query: query})
	// The generated errors can contain response bodies, addresses and local paths.
	switch {
	case resp != nil && resp.StatusCode != http.StatusOK:
		return capacityReport{}, fmt.Errorf("fleet capacity: HTTP %d", resp.StatusCode)
	case errors.Is(err, context.DeadlineExceeded):
		return capacityReport{}, errors.New("fleet capacity: snapshot timeout")
	case resp == nil:
		return capacityReport{}, errors.New("fleet capacity: snapshot transport failed")
	case err != nil || resp.JSON200 == nil:
		return capacityReport{}, errors.New("fleet capacity: cannot decode snapshot")
	}
	return capacityReportFor(*resp.JSON200, time.Now().UTC(), peers)
}

func capacityReportFor(s generated.Snapshot, now time.Time, peers bool) (capacityReport, error) {
	report := capacityReport{
		ReadAt: now.UTC(), IncludePeers: peers,
		AggregateIncomplete: s.AggregateIncomplete != nil && *s.AggregateIncomplete,
	}
	nodes, hosts := map[string]int{}, map[string]int{}
	var self int
	var hub bool
	for _, h := range s.Hosts {
		nodes[h.NodeID]++
		hosts[h.ID]++
		if h.Kind == "self" {
			self++
			hub = h.FederationRole == "hub"
		}
	}
	if self != 1 {
		return capacityReport{}, errors.New("fleet capacity: expected one self host")
	}
	sessions := make(map[string][]generated.SessionSummary)
	for _, session := range s.Sessions {
		sessions[session.HostID] = append(sessions[session.HostID], session)
	}
	for _, h := range s.Hosts {
		if !peers && h.Kind != "self" {
			continue
		}
		row := capacityHostFor(h, now)
		switch {
		case row.NodeID == "" || h.ID == "" || nodes[h.NodeID] > 1 || hosts[h.ID] > 1 ||
			(h.ConfigKey != "" && h.ConfigKey != h.NodeID):
			row.Reason = "ambiguous"
		case !h.Reachable:
			row.Reason = "offline"
		case h.ErrorData != nil:
			row.Reason = "error"
		case !hub && isCapacityDevbox(h):
			row.Reason = "summaryOnly"
		case s.Sessions == nil:
			row.Reason = "missing"
		default:
			row.Workload = countVisibleSessions(sessions[h.ID])
			if row.Workload == nil {
				row.Reason = "ambiguous"
			}
		}
		if !hub && isCapacityDevbox(h) {
			row.TmuxPolledAt = nil
			row.TmuxState = "unknown"
		}
		report.Hosts = append(report.Hosts, row)
	}
	slices.SortStableFunc(report.Hosts, func(a, b capacityHost) int { return strings.Compare(a.NodeID, b.NodeID) })
	return report, nil
}

func isCapacityDevbox(h generated.HostSummary) bool {
	return h.Kind == "devbox" || h.FederationRole == "devbox" || strings.HasPrefix(h.NodeID, "devbox:")
}

func countVisibleSessions(sessions []generated.SessionSummary) *visibleWorkload {
	counts := new(visibleWorkload)
	seen := map[string]string{}
	for _, session := range sessions {
		if session.ID == "" {
			return nil
		}
		if status, ok := seen[session.ID]; ok {
			if status != session.Status {
				return nil
			}
			continue
		}
		seen[session.ID] = session.Status
		switch session.Status {
		case "running":
			counts.Running++
		case "starting":
			counts.Starting++
		case "parked", "exited", "error":
		default:
			counts.Other++
		}
	}
	return counts
}

func capacityHostFor(h generated.HostSummary, now time.Time) capacityHost {
	row := capacityHost{Reachable: h.Reachable, TmuxState: "unknown", OperationAvailability: map[string]*bool{}}
	if federation.ValidNodeID(h.NodeID) {
		row.NodeID = h.NodeID
	} else if strings.HasPrefix(h.NodeID, "devbox:") {
		if id, err := config.NormalizeDefaultExecutionTarget(h.NodeID); err == nil && id == h.NodeID {
			row.NodeID = id
		}
	}
	switch h.Kind {
	case "self", "remote", "devbox":
		row.Kind = h.Kind
	}
	switch h.FederationRole {
	case "hub", "spoke", "devbox":
		row.FederationRole = string(h.FederationRole)
	}
	switch h.Platform {
	case "macos", "linux", "windows", "freebsd", "openbsd", "netbsd", "darwin":
		row.Platform = h.Platform
	}
	if h.Capabilities != nil && h.Capabilities.Features.TerminalBackend != nil {
		switch backend := *h.Capabilities.Features.TerminalBackend; backend {
		case "tmux", "rex":
			row.TerminalBackend = backend
		}
	}
	for _, op := range []string{fleet.OpWorkspaceWrite, fleet.OpWorktreeCreate, fleet.OpSessionEnsure} {
		row.OperationAvailability[op] = nil
		if availability, ok := h.OperationAvailability[op]; ok {
			row.OperationAvailability[op] = &availability.Available
		}
	}
	if h.TmuxLastPolledAt != nil && h.TmuxProbeError == nil && h.TmuxMetricsError == nil {
		if poll, err := time.Parse(time.RFC3339, *h.TmuxLastPolledAt); err == nil && !poll.IsZero() && !poll.After(now) {
			row.TmuxPolledAt = new(poll.UTC())
			row.TmuxState = "fresh"
			if now.Sub(poll) > capacityStaleAfter {
				row.TmuxState = "stale"
			}
		}
	}
	return row
}

func capacityValue[T any](v *T) string {
	if v == nil {
		return "?"
	}
	return fmt.Sprint(*v)
}

func capacityLabel(s string) string {
	if s == "" {
		return "?"
	}
	return s
}

func writeCapacity(w io.Writer, report capacityReport, asJSON bool) error {
	if asJSON {
		return json.MarshalWrite(w, report, json.Deterministic(true))
	}
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintf(tw, "Read %s (include peers: %t)\n", report.ReadAt.Format(time.RFC3339), report.IncludePeers)
	if report.AggregateIncomplete {
		fmt.Fprintln(tw, "Warning: fleet snapshot incomplete")
	}
	fmt.Fprintln(tw, "NODE\tKIND\tROLE\tOS\tUP\tBACKEND\tWRITE\tCREATE\tENSURE\tRUN/START/OTHER\tTMUX\tPOLLED AT")
	for _, h := range report.Hosts {
		work := "? (" + h.Reason + ")"
		if c := h.Workload; c != nil {
			work = fmt.Sprintf("%d/%d/%d", c.Running, c.Starting, c.Other)
		}
		poll := "?"
		if h.TmuxPolledAt != nil {
			poll = h.TmuxPolledAt.Format(time.RFC3339)
		}
		ops := h.OperationAvailability
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%t\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			capacityLabel(h.NodeID), capacityLabel(h.Kind), capacityLabel(h.FederationRole),
			capacityLabel(h.Platform), h.Reachable, capacityLabel(h.TerminalBackend),
			capacityValue(ops[fleet.OpWorkspaceWrite]), capacityValue(ops[fleet.OpWorktreeCreate]), capacityValue(ops[fleet.OpSessionEnsure]),
			work, h.TmuxState, poll)
	}
	return tw.Flush()
}
