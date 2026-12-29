package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/kit/tui/termtext"

	"go.kenn.io/forge/internal/apiclient"
	"go.kenn.io/forge/internal/apiclient/generated"
	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/daemonclient"
	"go.kenn.io/forge/internal/fleet"
)

const (
	capacityStaleAfter = 30 * time.Second
	capacityClockSkew  = 5 * time.Second
)

type capacityReport struct {
	ReadAt              time.Time      `json:"readAt"`
	AggregateIncomplete bool           `json:"aggregateIncomplete"`
	Hosts               []capacityHost `json:"hosts"`
}

type capacityHost struct {
	NodeID                string                                         `json:"nodeID"`
	Kind                  string                                         `json:"kind"`
	FederationRole        string                                         `json:"federationRole"`
	Platform              string                                         `json:"platform"`
	Reachable             bool                                           `json:"reachable"`
	TerminalBackend       *string                                        `json:"terminalBackend"`
	OperationAvailability map[string]generated.HostOperationAvailability `json:"operationAvailability"`
	Workload              *visibleWorkload                               `json:"workload"`
	Capacity              *capacityReading                               `json:"capacity"`
}

type visibleWorkload struct {
	Running  int `json:"running"`
	Starting int `json:"starting"`
}

type capacityReading struct {
	generated.HostCapacity
	State string `json:"state"`
}

func newFleetCapacityCommand(options fleetCLIOptions) *cobra.Command {
	var path string
	var timeout time.Duration
	var peers, asJSON bool
	cmd := &cobra.Command{
		Use: "capacity", Short: "Show visible workloads, operations and optional host readings", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if timeout <= 0 {
				return errors.New("--timeout must be positive")
			}
			snapshot, err := readFleetSnapshot(cmd.Context(), path, timeout, peers)
			if err != nil {
				return err
			}
			report := capacityReportFor(snapshot, time.Now().UTC())
			if asJSON {
				return json.MarshalWrite(options.Stdout, report, json.Deterministic(true), jsontext.WithIndent("  "))
			}
			return writeCapacityTable(options.Stdout, report)
		},
	}
	cmd.Flags().StringVar(&path, "config", config.DefaultConfigPath(), "Path to the Forge config")
	cmd.Flags().DurationVar(&timeout, "timeout", 30*time.Second, "Snapshot request timeout")
	cmd.Flags().BoolVar(&peers, "include-peers", false, "Include peers visible to this daemon")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print JSON")
	return cmd
}

func readFleetSnapshot(ctx context.Context, path string, timeout time.Duration, peers bool) (*generated.Snapshot, error) {
	daemon, err := daemonclient.Discover(path, timeout)
	if err != nil {
		return nil, err
	}
	client, err := apiclient.NewWithHTTPClient(daemon.BaseURL, daemon.Client)
	if err != nil {
		return nil, fmt.Errorf("create fleet API client: %w", err)
	}
	response, err := client.HTTP.GetSnapshotWithResponse(ctx, &generated.GetSnapshotRequestOptions{
		Query: &generated.GetSnapshotQuery{IncludePeers: &peers},
	})
	if err != nil {
		return nil, fmt.Errorf("read fleet snapshot: %w", err)
	}
	return response.JSON200, nil
}

func capacityReportFor(s *generated.Snapshot, now time.Time) capacityReport {
	report := capacityReport{
		ReadAt: now, AggregateIncomplete: s.AggregateIncomplete != nil && *s.AggregateIncomplete,
		Hosts: make([]capacityHost, 0, len(s.Hosts)),
	}
	workloads := make(map[string]visibleWorkload)
	for _, session := range s.Sessions {
		counts := workloads[session.HostID]
		switch session.Status {
		case "running":
			counts.Running++
		case "starting":
			counts.Starting++
		}
		workloads[session.HostID] = counts
	}
	for _, h := range s.Hosts {
		row := capacityHost{
			NodeID: h.NodeID, Kind: h.Kind, FederationRole: string(h.FederationRole),
			Platform: h.Platform, Reachable: h.Reachable, OperationAvailability: h.OperationAvailability,
		}
		if h.Capabilities != nil {
			row.TerminalBackend = h.Capabilities.Features.TerminalBackend
		}
		// The daemon denies workspace reads for offline hosts and for devboxes
		// whose work it withholds from a spoke, so zero would be wrong there.
		if h.OperationAvailability[fleet.OpWorkspaceRead].Available {
			row.Workload = new(workloads[h.ID])
		}
		if h.Capacity != nil {
			row.Capacity = &capacityReading{HostCapacity: *h.Capacity, State: "fresh"}
			switch age := now.Sub(h.Capacity.SampledAt); {
			case age > capacityStaleAfter:
				row.Capacity.State = "stale"
			case age < -capacityClockSkew:
				row.Capacity.State = "future"
			}
		}
		report.Hosts = append(report.Hosts, row)
	}
	return report
}

func capacityValue[T any](v *T) string {
	if v == nil {
		return "?"
	}
	return fmt.Sprint(*v)
}

func writeCapacityTable(w io.Writer, report capacityReport) error {
	rows := [][]string{{"Read " + report.ReadAt.Format(time.RFC3339)}}
	if report.AggregateIncomplete {
		rows = append(rows, []string{"Warning: fleet snapshot incomplete"})
	}
	rows = append(rows, []string{"NODE", "KIND", "ROLE", "OS", "UP", "BACKEND", "WRITE", "CREATE", "ENSURE", "RUNNING/STARTING"})
	for _, h := range report.Hosts {
		work := "?"
		if h.Workload != nil {
			work = fmt.Sprintf("%d/%d", h.Workload.Running, h.Workload.Starting)
		}
		ops := h.OperationAvailability
		rows = append(rows, []string{
			h.NodeID, h.Kind, h.FederationRole, cmp.Or(h.Platform, "?"), strconv.FormatBool(h.Reachable), capacityValue(h.TerminalBackend),
			strconv.FormatBool(ops[fleet.OpWorkspaceWrite].Available), strconv.FormatBool(ops[fleet.OpWorktreeCreate].Available),
			strconv.FormatBool(ops[fleet.OpSessionEnsure].Available), work,
		})
	}
	rows = append(rows, []string{}, []string{"NODE", "CPUS", "LOAD1", "AVAILABLE/TOTAL (BYTES)", "SAMPLE", "SAMPLED AT"})
	for _, h := range report.Hosts {
		c, at := capacityReading{State: "not reported"}, "?"
		if h.Capacity != nil {
			c, at = *h.Capacity, h.Capacity.SampledAt.UTC().Format(time.RFC3339)
		}
		rows = append(rows, []string{
			h.NodeID, capacityValue(c.LogicalCPUs), capacityValue(c.Load1),
			capacityValue(c.MemoryAvailableBytes) + "/" + capacityValue(c.MemoryTotalBytes), c.State, at,
		})
	}
	return termtext.WriteTable(w, rows)
}
