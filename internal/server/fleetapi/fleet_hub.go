package fleetapi

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"go.kenn.io/forge/internal/apiclient/generated"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/fleet"
)

const (
	maxFederationSnapshotBytes = 32 << 20
	maxFederationProblemBytes  = 64 << 10
)

// buildFleetSnapshot projects one observer-relative view. Hubs build
// the neutral aggregate from member raw snapshots; nodes consume that one
// aggregate and replace their own entries with fresh local authority.
func (s *Handler) buildFleetSnapshot(
	ctx context.Context,
	includePeers bool,
) (fleet.Snapshot, error) {
	fleetConfig := s.configSnapshot().Fleet
	federationActive, federationUnavailableReason := s.federationStatus()
	hubRole := fleetConfig.RoleOrDefault() == config.FleetRoleHub
	fetchHub := !hubRole && includePeers && fleetConfig.Enabled &&
		fleetConfig.Hub != nil && federationActive
	// Member and hub reads take nothing from the local inventory, so they run
	// while it builds.
	fetchCtx, cancelFetch := context.WithCancel(ctx)
	defer cancelFetch()
	var fetch sync.WaitGroup
	var peerResults []fleet.PeerResult
	var hubAggregate fleet.NeutralSnapshot
	var hubErr error
	switch {
	case hubRole && includePeers:
		fetch.Go(func() {
			peerResults = s.fetchPeerResults(fetchCtx, fleetConfig, fleetConfig.PeerTimeoutOrDefault())
		})
	case fetchHub:
		memberTimeout := fleetConfig.PeerTimeoutOrDefault()
		fetch.Go(func() {
			hubAggregate, hubErr = s.fetchHubAggregate(
				fetchCtx, *fleetConfig.Hub,
				hubAggregateTimeout(memberTimeout), memberTimeout,
			)
		})
	}
	local, err := s.buildLocalRaw(ctx)
	if err != nil {
		cancelFetch()
		fetch.Wait()
		return fleet.Snapshot{}, err
	}
	role := fleet.RoleHub
	aggregate := fleet.BuildNeutralAggregate(local, nil)
	aggregateIncomplete := false
	localProviderState := false

	if hubRole {
		fetch.Wait()
		aggregate, err = s.buildHubAggregate(ctx, local, peerResults)
		if err != nil {
			return fleet.Snapshot{}, err
		}
	} else {
		role = fleet.RoleSpoke
		var providerState sync.WaitGroup
		var pulled []fleet.RawWorkspace
		if fleetConfig.Enabled && fleetConfig.Hub != nil && federationActive {
			workspaces := slices.Clone(local.Workspaces)
			timeout := hubAggregateTimeout(fleetConfig.PeerTimeoutOrDefault())
			providerState.Go(func() {
				pulled, localProviderState = s.pullHubProviderState(ctx, workspaces, timeout)
			})
		}
		if includePeers && fleetConfig.Enabled && fleetConfig.Hub != nil {
			if !federationActive {
				aggregateIncomplete = true
				message := strings.TrimSpace(federationUnavailableReason)
				if message == "" {
					message = "hub activation required"
				}
				aggregate = fleet.BuildNeutralAggregate(local, []fleet.PeerResult{{
					NodeID:     fleet.NodeID(fleetConfig.Hub.NodeID),
					Name:       fleetConfig.Hub.Name,
					BaseURL:    fleetConfig.Hub.BaseURL,
					Role:       fleet.RoleHub,
					ObservedAt: s.now().UTC().Format(time.RFC3339),
					Err:        &message,
				}})
			} else {
				fetch.Wait()
				aggregate = hubAggregate
				if hubErr != nil {
					aggregateIncomplete = true
					message := "hub aggregate unavailable: " + hubErr.Error()
					aggregate = fleet.BuildNeutralAggregate(local, []fleet.PeerResult{{
						NodeID:     fleet.NodeID(fleetConfig.Hub.NodeID),
						Name:       fleetConfig.Hub.Name,
						BaseURL:    fleetConfig.Hub.BaseURL,
						Role:       fleet.RoleHub,
						ObservedAt: s.now().UTC().Format(time.RFC3339),
						Err:        &message,
					}})
				}
			}
		}
		providerState.Wait()
		if localProviderState {
			local.Workspaces = pulled
		}
	}

	snapshot := fleet.ProjectForObserver(
		aggregate,
		local,
		fleet.Observer{
			NodeID: local.NodeID, Role: role, LocalProviderState: localProviderState,
		},
	)
	snapshot.AggregateIncomplete = aggregateIncomplete
	return snapshot, nil
}

// buildLocalRawAlongside builds the local raw inventory while fetch runs.
// fetch must not need the inventory; it is canceled when the build fails.
func (s *Handler) buildLocalRawAlongside(
	ctx context.Context, fetch func(context.Context),
) (fleet.RawSnapshot, error) {
	fetchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wait sync.WaitGroup
	wait.Go(func() { fetch(fetchCtx) })
	local, err := s.buildLocalRaw(ctx)
	if err != nil {
		cancel()
	}
	wait.Wait()
	return local, err
}

// pullHubProviderState asks the hub for the provider state of this spoke's own
// workspaces. The hub may be unable to reach the spoke, so the spoke cannot
// rely on the hub's aggregate to carry that state. It runs alongside the
// aggregate fetch within the same budget; on failure the caller falls back to
// whatever state the aggregate carries.
func (s *Handler) pullHubProviderState(
	ctx context.Context, workspaces []fleet.RawWorkspace, timeout time.Duration,
) ([]fleet.RawWorkspace, bool) {
	if s.workspaceProviderState == nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	enriched, err := s.workspaceProviderState(ctx, workspaces)
	if err != nil {
		slog.Warn("load hub provider state for local workspaces", "err", err)
		return nil, false
	}
	return enriched, true
}

func hubAggregateTimeout(memberTimeout time.Duration) time.Duration {
	return 2 * memberTimeout
}

func (s *Handler) buildHubAggregate(
	ctx context.Context,
	local fleet.RawSnapshot,
	results []fleet.PeerResult,
) (fleet.NeutralSnapshot, error) {
	aggregate := fleet.BuildNeutralAggregate(local, results)
	return fleet.EnrichProviderState(ctx, s.db, aggregate, s.deferredMergeInFlight)
}

// fetchPeerResults fans out to enrolled members and execution targets.
func (s *Handler) fetchPeerResults(
	ctx context.Context,
	fleetConfig config.Fleet,
	memberTimeout time.Duration,
) []fleet.PeerResult {
	var results []fleet.PeerResult
	var members sync.WaitGroup
	if fleetConfig.Enabled && len(fleetConfig.Members) > 0 {
		members.Go(func() {
			results = s.fetchMemberResults(ctx, fleetConfig, memberTimeout)
		})
	}
	var targets []fleet.PeerResult
	if s.executionTargets != nil {
		targets = s.executionTargets(ctx, memberTimeout)
	}
	members.Wait()
	return append(results, targets...)
}

// fetchMemberResults fans out to each active member's raw endpoint.
func (s *Handler) fetchMemberResults(
	ctx context.Context,
	fleetConfig config.Fleet,
	timeout time.Duration,
) []fleet.PeerResult {
	members := make([]config.FleetMember, 0, len(fleetConfig.Members))
	for _, member := range fleetConfig.Members {
		if s.memberReachable(member) {
			members = append(members, member)
		}
	}
	results := make([]fleet.PeerResult, len(members))
	var wait sync.WaitGroup
	for index, member := range members {
		wait.Add(1)
		go func(index int, member config.FleetMember) {
			defer wait.Done()
			results[index] = s.fetchMemberRaw(ctx, member, timeout)
		}(index, member)
	}
	wait.Wait()
	return results
}

// fetchMemberRaw captures every peer failure as a degraded result so one bad
// member cannot fail the hub's aggregate.
func (s *Handler) fetchMemberRaw(
	ctx context.Context,
	member config.FleetMember,
	timeout time.Duration,
) fleet.PeerResult {
	result := fleet.PeerResult{
		NodeID: fleet.NodeID(member.NodeID), Name: member.Name,
		BaseURL:    member.BaseURL,
		Role:       fleet.RoleSpoke,
		ObservedAt: s.now().UTC().Format(time.RFC3339),
	}
	target, ok := s.resolveEnrolledSpoke(member)
	if !ok {
		result.Err = new("federation credential unavailable")
		return result
	}
	raw, err := s.fetchRawSnapshot(ctx, target, timeout)
	if err != nil {
		result.Err = errPtr(err)
		return result
	}
	if raw.NodeID != result.NodeID {
		result.Err = new("member snapshot node ID does not match enrollment")
		return result
	}
	result.Reachable = true
	result.Platform = raw.Host.Platform
	result.Raw = &raw
	return result
}

func (s *Handler) fetchRawSnapshot(
	ctx context.Context,
	target fleetHostTarget,
	timeout time.Duration,
) (fleet.RawSnapshot, error) {
	var raw fleet.RawSnapshot
	request, err := generated.NewGetSnapshotRawRequest(ctx, target.member.BaseURL+"/api/v1")
	if err != nil {
		return fleet.RawSnapshot{}, err
	}
	err = s.fetchFederationJSON(
		ctx, target, target.clients.rest, timeout, request, &raw,
	)
	if err != nil {
		return fleet.RawSnapshot{}, err
	}
	if raw.ProtocolVersion != federation.ProtocolVersion {
		return fleet.RawSnapshot{}, fmt.Errorf(
			"unsupported protocolVersion %d", raw.ProtocolVersion,
		)
	}
	return raw, nil
}

func (s *Handler) fetchHubAggregate(
	ctx context.Context,
	hub config.FleetHub,
	timeout time.Duration,
	memberTimeout time.Duration,
) (fleet.NeutralSnapshot, error) {
	member := config.FleetMember{
		NodeID: hub.NodeID, Name: hub.Name,
		BaseURL: hub.BaseURL, State: federation.EnrollmentActive,
	}
	target, ok := s.resolveEnrolledMember(member)
	if !ok {
		return fleet.NeutralSnapshot{}, errors.New("federation credential unavailable")
	}
	var aggregate fleet.NeutralSnapshot
	request, err := generated.NewGetSnapshotAggregateRequest(ctx, target.member.BaseURL+"/api/v1", &generated.GetSnapshotAggregateRequestOptions{Query: &generated.GetSnapshotAggregateQuery{MemberTimeout: new(memberTimeout.String())}})
	if err != nil {
		return fleet.NeutralSnapshot{}, err
	}
	if err := s.fetchFederationJSON(
		ctx, target, target.clients.proxy, timeout,
		request, &aggregate,
	); err != nil {
		return fleet.NeutralSnapshot{}, err
	}
	if aggregate.ProtocolVersion != federation.ProtocolVersion {
		return fleet.NeutralSnapshot{}, fmt.Errorf(
			"unsupported protocolVersion %d", aggregate.ProtocolVersion,
		)
	}
	if !neutralSnapshotContainsNode(aggregate, fleet.NodeID(hub.NodeID)) {
		return fleet.NeutralSnapshot{}, errors.New("hub aggregate does not contain its enrolled node ID")
	}
	return aggregate, nil
}

func (s *Handler) fetchFederationJSON(
	ctx context.Context,
	target fleetHostTarget,
	client *http.Client,
	timeout time.Duration,
	request *http.Request,
	destination any,
) error {
	requestContext, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	request = request.Clone(requestContext)
	s.authorizeFederationRequest(request.Header, target.credential)
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		return federationPeerResponseError(response)
	}
	body, err := io.ReadAll(io.LimitReader(
		response.Body, maxFederationSnapshotBytes+1,
	))
	if err != nil {
		return fmt.Errorf("read federation snapshot: %w", err)
	}
	if len(body) > maxFederationSnapshotBytes {
		return errors.New("federation snapshot exceeds response limit")
	}
	if err := json.Unmarshal(body, destination); err != nil {
		return fmt.Errorf("decode federation snapshot: %w", err)
	}
	return nil
}

// federationPeerStatusError keeps a peer's HTTP status and problem reason
// beside the operator-facing message, so callers can branch on a refusal.
type federationPeerStatusError struct {
	StatusCode int
	Reason     string
	message    error
}

func (e *federationPeerStatusError) Error() string { return e.message.Error() }

func federationPeerResponseError(response *http.Response) error {
	reason, message := describeFederationPeerProblem(response)
	return &federationPeerStatusError{
		StatusCode: response.StatusCode, Reason: reason, message: message,
	}
}

func describeFederationPeerProblem(response *http.Response) (string, error) {
	body, err := io.ReadAll(io.LimitReader(
		response.Body, maxFederationProblemBytes+1,
	))
	if err != nil || len(body) > maxFederationProblemBytes {
		return "", fmt.Errorf("peer returned HTTP %d", response.StatusCode)
	}
	var problem struct {
		Detail  string `json:"detail"`
		Details struct {
			Reason string `json:"reason"`
		} `json:"details"`
	}
	if json.Unmarshal(body, &problem) != nil {
		return "", fmt.Errorf("peer returned HTTP %d", response.StatusCode)
	}
	reason := problem.Details.Reason
	detail := strings.Join(strings.Fields(problem.Detail), " ")
	switch reason {
	case "federationEnrollmentInactive":
		return reason, errors.New(
			"peer fleet authorization is inactive; check its service startup logs and hub connectivity",
		)
	case "federationSubjectMismatch":
		return reason, errors.New("peer rejected the hub identity; check its fleet enrollment")
	}
	if detail == "" {
		return reason, fmt.Errorf("peer returned HTTP %d", response.StatusCode)
	}
	if reason != "" {
		return reason, fmt.Errorf(
			"peer returned HTTP %d: %s (%s)",
			response.StatusCode, detail, reason,
		)
	}
	return reason, fmt.Errorf("peer returned HTTP %d: %s", response.StatusCode, detail)
}

func neutralSnapshotContainsNode(
	aggregate fleet.NeutralSnapshot,
	nodeID fleet.NodeID,
) bool {
	for _, host := range aggregate.Hosts {
		if host.NodeID == nodeID {
			return true
		}
	}
	return false
}

func errPtr(err error) *string {
	message := err.Error()
	return &message
}
