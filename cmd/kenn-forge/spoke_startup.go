package main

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
	"time"

	"github.com/cenkalti/backoff/v7"

	"go.kenn.io/forge/internal/apiclient/generated"

	"go.kenn.io/forge/internal/config"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/federation"
	"go.kenn.io/forge/internal/federationauth"
	"go.kenn.io/forge/internal/providerplane"
	"go.kenn.io/forge/internal/server/fleetapi"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/tracing"
)

type federationSpokeStartupState string

const (
	federationStartupHub            federationSpokeStartupState = "hub"
	federationStartupActive         federationSpokeStartupState = "active"
	federationStartupActionRequired federationSpokeStartupState = "action_required"
	federationStartupIncompatible   federationSpokeStartupState = "incompatible"

	maxSpokeActivationResponseBytes = 1 << 20
	spokeActivationAttempts         = 3
	spokeActivationRenewalInterval  = 6 * time.Hour
	spokeActivationRetryInterval    = time.Minute
)

var (
	errHubProtocolMismatch      = errors.New("hub federation protocol is incompatible")
	errHubActivationInvalid     = errors.New("hub federation activation response is invalid")
	errSpokeActivationSuspended = errors.New("fleet spoke activation renewal is suspended")
	errSpokeActivationInactive  = errors.New("fleet spoke enrollment is inactive")
	errHubRevokedEnrollment     = errors.New("the fleet hub revoked this spoke's enrollment")
)

type federationSpokeStartup struct {
	State  federationSpokeStartupState
	Reason string
	// awaitsFirstActivation reports a pending enrollment whose activation
	// failed in a way a later attempt can clear, such as an unreachable hub.
	awaitsFirstActivation bool
	// retryable reports a transient hub activation error that can clear once
	// the hub becomes reachable again.
	retryable bool
}

func (s federationSpokeStartup) Active() bool {
	return s.State == federationStartupActive
}

// validateFederationSpokeLocal verifies the local enrollment, config binding,
// preparation seal, and outbound credential without performing any network I/O.
func validateFederationSpokeLocal(
	ctx context.Context,
	database *db.DB,
	cfg *config.Config,
	nodeID string,
	enrollments *federation.Store,
	credentials *federationauth.Store,
) (federation.LocalEnrollment, federationauth.Credential, *federationSpokeStartup) {
	fail := func(state federationSpokeStartupState, reason string) *federationSpokeStartup {
		return &federationSpokeStartup{State: state, Reason: reason}
	}
	if cfg == nil || cfg.Fleet.RoleOrDefault() != config.FleetRoleSpoke {
		return federation.LocalEnrollment{}, federationauth.Credential{}, &federationSpokeStartup{State: federationStartupHub}
	}
	if cfg.Fleet.Hub == nil {
		return federation.LocalEnrollment{}, federationauth.Credential{}, fail(federationStartupActionRequired, "fleet spoke hub binding is missing")
	}
	local, ok := enrollments.Local()
	if !ok || local.Preparation == nil {
		return federation.LocalEnrollment{}, federationauth.Credential{}, fail(federationStartupActionRequired, "fleet spoke preparation seal is missing")
	}
	if local.ProtocolVersion != federation.ProtocolVersion ||
		local.Preparation.ProtocolVersion != federation.ProtocolVersion {
		return federation.LocalEnrollment{}, federationauth.Credential{}, fail(federationStartupIncompatible, "fleet spoke enrollment protocol is incompatible")
	}
	hub := cfg.Fleet.Hub
	if local.State == federation.EnrollmentRevoked || local.NodeID != nodeID ||
		local.SpokeBaseURL != cfg.Fleet.BaseURL ||
		local.HubID != hub.NodeID ||
		local.HubURL != hub.BaseURL ||
		local.Preparation.EnrollmentID != local.EnrollmentID ||
		local.Preparation.NodeID != local.NodeID ||
		local.Preparation.HubID != local.HubID {
		return federation.LocalEnrollment{}, federationauth.Credential{}, fail(federationStartupActionRequired, "fleet spoke config does not match its sealed enrollment")
	}
	if database == nil {
		return federation.LocalEnrollment{}, federationauth.Credential{}, fail(federationStartupActionRequired, "fleet spoke preparation database is unavailable")
	}
	preparation, err := database.GetSpokePreparation(ctx)
	if err != nil || preparation.Phase != db.SpokePreparationSealed ||
		preparation.EnrollmentID != local.EnrollmentID ||
		preparation.LocalNodeID != local.NodeID ||
		preparation.HubNodeID != local.HubID ||
		preparation.ProtocolVersion != local.ProtocolVersion ||
		preparation.PreparationDigest != local.Preparation.PreparationDigest ||
		preparation.PreparationSeal != local.Preparation.Seal {
		return federation.LocalEnrollment{}, federationauth.Credential{}, fail(federationStartupActionRequired, "fleet spoke preparation state does not match its sealed enrollment")
	}
	credential, ok := credentials.Outbound(local.HubID)
	if !ok || !slices.Contains(credential.Scopes, federationauth.ScopeEnrollmentActivate) {
		return federation.LocalEnrollment{}, federationauth.Credential{}, fail(federationStartupActionRequired, "fleet spoke hub credential is unavailable")
	}
	return local, credential, nil
}

func activateFederationSpokeAtStartup(
	ctx context.Context,
	database *db.DB,
	cfg *config.Config,
	nodeID string,
	enrollments *federation.Store,
	credentials *federationauth.Store,
	httpClient *http.Client,
) federationSpokeStartup {
	local, credential, early := validateFederationSpokeLocal(
		ctx, database, cfg, nodeID, enrollments, credentials,
	)
	if early != nil {
		return *early
	}
	fail := func(state federationSpokeStartupState, reason string) federationSpokeStartup {
		return federationSpokeStartup{State: state, Reason: reason}
	}
	if local.State == federation.EnrollmentActive && !cfg.Fleet.Enabled {
		if err := promoteFederationSpokeCredentialScopes(
			credentials, local.HubID,
		); err != nil {
			return fail(
				federationStartupActionRequired,
				"repair fleet spoke credential scopes: "+err.Error(),
			)
		}
		return federationSpokeStartup{State: federationStartupActive}
	}
	if !cfg.Fleet.Enabled {
		return fail(
			federationStartupActionRequired,
			"fleet spoke activation cannot complete while federation is disabled",
		)
	}

	client := spokeActivationHTTPClient(httpClient)
	policy := backoff.NewExponentialBackOff()
	policy.InitialInterval = 100 * time.Millisecond
	policy.Multiplier = 2
	policy.MaxInterval = 200 * time.Millisecond
	activationValidUntil, retryErr := backoff.Retry(ctx, func() (time.Time, error) {
		validUntil, activationErr := validateAndActivateFederationSpoke(
			ctx, client, local, credential,
		)
		if activationErr != nil && !isRetryableSpokeActivationError(activationErr) {
			return validUntil, backoff.Permanent(activationErr)
		}
		return validUntil, activationErr
	}, backoff.WithBackOff(policy), backoff.WithMaxTries(spokeActivationAttempts),
		backoff.WithMaxElapsedTime(0))
	activationErr := retryErr
	if retryErr != nil {
		retryFailure := backoff.AsRetryError(retryErr)
		if ctx.Err() != nil && errors.Is(retryFailure.Cause, context.Cause(ctx)) {
			return fail(
				federationStartupActionRequired,
				"fleet spoke hub activation failed: "+ctx.Err().Error(),
			)
		}
		activationErr = retryFailure.LastErr
	}
	if activationErr == nil {
		if err := enrollments.MarkLocalActive(
			ctx, local.EnrollmentID, activationValidUntil,
		); err != nil {
			return fail(federationStartupActionRequired, "persist fleet spoke activation: "+err.Error())
		}
		if err := promoteFederationSpokeCredentialScopes(
			credentials, local.HubID,
		); err != nil {
			return fail(federationStartupActionRequired, "activate federation credentials: "+err.Error())
		}
		return federationSpokeStartup{State: federationStartupActive}
	}

	if errors.Is(activationErr, errHubRevokedEnrollment) {
		if err := fleetapi.RevokeLocalEnrollment(
			ctx, enrollments, credentials, database, local,
		); err != nil {
			return fail(federationStartupActionRequired, "record fleet spoke revocation: "+err.Error())
		}
		return fail(
			federationStartupActionRequired,
			errHubRevokedEnrollment.Error()+"; run kenn-forge fleet leave to return it to standalone operation",
		)
	}
	if errors.Is(activationErr, errHubProtocolMismatch) {
		if err := suspendFederationSpokeActivation(
			ctx, enrollments, credentials, local,
		); err != nil {
			slog.Error(
				"suspend incompatible fleet spoke activation",
				"activation_err", activationErr, "err", err,
			)
		}
		return fail(federationStartupIncompatible, activationErr.Error())
	}
	if isRetryableSpokeActivationError(activationErr) &&
		local.State == federation.EnrollmentActive &&
		local.ActivationValidUntil.After(time.Now().UTC()) {
		if err := promoteFederationSpokeCredentialScopes(
			credentials, local.HubID,
		); err != nil {
			return fail(
				federationStartupActionRequired,
				"repair fleet spoke credential scopes: "+err.Error(),
			)
		}
		return federationSpokeStartup{State: federationStartupActive}
	}
	if !isRetryableSpokeActivationError(activationErr) {
		if err := suspendFederationSpokeActivation(
			ctx, enrollments, credentials, local,
		); err != nil {
			return fail(
				federationStartupActionRequired,
				"invalidate fleet spoke activation lease: "+err.Error(),
			)
		}
	}
	result := fail(
		federationStartupActionRequired,
		"fleet spoke hub activation failed: "+activationErr.Error(),
	)
	result.retryable = isRetryableSpokeActivationError(activationErr)
	result.awaitsFirstActivation = result.retryable &&
		local.State == federation.EnrollmentPending
	return result
}

func validateFederationHubOrigin(
	cfg *config.Config, enrollments *federation.Store,
) error {
	if cfg == nil || cfg.Fleet.RoleOrDefault() != config.FleetRoleHub ||
		enrollments == nil {
		return nil
	}
	for _, enrollment := range enrollments.List() {
		if enrollment.State == federation.EnrollmentRevoked {
			continue
		}
		if enrollment.HubURL != cfg.Fleet.BaseURL {
			return errors.New(
				"fleet.base_url does not match an enrolled member; revoke all members before changing the hub origin",
			)
		}
	}
	return nil
}

func promoteFederationSpokeCredentialScopes(
	credentials *federationauth.Store, hubID string,
) error {
	if err := credentials.UpdateInboundScopes(
		hubID, federationauth.HubToSpokeScopes(),
	); err != nil {
		return fmt.Errorf("promote hub credential: %w", err)
	}
	if err := credentials.UpdateOutboundScopes(
		hubID, federationauth.SpokeToHubScopes(),
	); err != nil {
		return fmt.Errorf("promote spoke credential: %w", err)
	}
	return nil
}

type spokeActivationHTTPError struct {
	status int
}

func (e *spokeActivationHTTPError) Error() string {
	return fmt.Sprintf("hub returned HTTP %d", e.status)
}

func isRetryableSpokeActivationError(err error) bool {
	if errors.Is(err, errHubProtocolMismatch) ||
		errors.Is(err, errHubActivationInvalid) ||
		errors.Is(err, errHubRevokedEnrollment) {
		return false
	}
	if responseErr, ok := errors.AsType[*spokeActivationHTTPError](err); ok {
		return federation.RetryableHubStatus(responseErr.status)
	}
	return true
}

func validateAndActivateFederationSpoke(
	ctx context.Context,
	client *http.Client,
	local federation.LocalEnrollment,
	credential federationauth.Credential,
) (time.Time, error) {
	var identity struct {
		NodeID          string `json:"node_id"`
		ProtocolVersion int    `json:"protocol_version"`
	}
	request, err := generated.NewGetFederationIdentityRequest(ctx, local.HubURL+"/api/v1")
	if err != nil {
		return time.Time{}, err
	}
	if err := doSpokeActivationJSON(client, request, local.NodeID, credential.Token, &identity); err != nil {
		return time.Time{}, err
	}
	if identity.ProtocolVersion != federation.ProtocolVersion {
		return time.Time{}, fmt.Errorf(
			"%w: expected %d, got %d",
			errHubProtocolMismatch,
			federation.ProtocolVersion, identity.ProtocolVersion,
		)
	}
	if identity.NodeID != local.HubID {
		return time.Time{}, fmt.Errorf(
			"%w: hub identity does not match the sealed enrollment",
			errHubActivationInvalid,
		)
	}
	var active federation.Enrollment
	request, err = generated.NewActivateFederationEnrollmentRequest(ctx, local.HubURL+"/api/v1", &generated.ActivateFederationEnrollmentRequestOptions{
		PathParams: &generated.ActivateFederationEnrollmentPath{EnrollmentID: local.EnrollmentID},
		Body: &generated.ActivateFederationEnrollmentBody{
			ProtocolVersion: federation.ProtocolVersion, ActivationLeaseVersion: federation.ActivationLeaseVersion, PreparationSeal: local.Preparation.Seal,
		},
	})
	if err != nil {
		return time.Time{}, err
	}
	if err := doSpokeActivationJSON(client, request, local.NodeID, credential.Token, &active); err != nil {
		return time.Time{}, err
	}
	if active.ID != local.EnrollmentID || active.NodeID != local.NodeID ||
		active.HubID != local.HubID ||
		active.ProtocolVersion != federation.ProtocolVersion ||
		active.ActivationLeaseVersion != federation.ActivationLeaseVersion ||
		active.State != federation.EnrollmentActive {
		return time.Time{}, fmt.Errorf(
			"%w: response does not match the sealed enrollment",
			errHubActivationInvalid,
		)
	}
	now := time.Now().UTC()
	validUntil := active.ActivationValidUntil.UTC()
	// A hub clock at least a lease duration behind produces an expired lease.
	if !validUntil.After(now) {
		return time.Time{}, fmt.Errorf(
			"%w: response has an invalid lease", errHubActivationInvalid,
		)
	}
	// The hub's clock may differ, so bound trust using the spoke's clock.
	if limit := now.Add(federation.SpokeActivationLeaseDuration); validUntil.After(limit) {
		validUntil = limit
	}
	return validUntil, nil
}

func maintainFederationSpokeActivation(
	ctx context.Context,
	database *db.DB,
	enrollments *federation.Store,
	credentials *federationauth.Store,
	httpClient *http.Client,
	immediate bool,
	onLostActivation func(reason string, revoked bool),
) {
	initialDelay := nextSpokeActivationRenewal(enrollments, time.Now().UTC())
	if immediate {
		initialDelay = 0
	}
	timer := time.NewTimer(initialDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		delay := spokeActivationRenewalInterval
		if err := renewFederationSpokeActivation(
			ctx, database, enrollments, credentials, spokeActivationHTTPClient(httpClient),
		); err != nil {
			if errors.Is(err, errSpokeActivationSuspended) ||
				errors.Is(err, errSpokeActivationInactive) {
				slog.Warn("stop fleet spoke activation lease renewal", "err", err)
				if onLostActivation != nil {
					reason, revoked := spokeActivationLossReason(err)
					onLostActivation(reason, revoked)
				}
				return
			}
			delay = spokeActivationRetryInterval
			slog.Warn("renew fleet spoke activation lease", "err", err)
		}
		timer.Reset(delay)
	}
}

func spokeActivationLossReason(err error) (string, bool) {
	if errors.Is(err, errHubRevokedEnrollment) {
		return errHubRevokedEnrollment.Error() +
			"; run kenn-forge fleet leave to return it to standalone operation", true
	}
	if errors.Is(err, errSpokeActivationSuspended) {
		cause := err.Error()
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			var parts []string
			for _, sub := range joined.Unwrap() {
				if sub != nil && !errors.Is(sub, errSpokeActivationSuspended) {
					parts = append(parts, sub.Error())
				}
			}
			if len(parts) > 0 {
				cause = strings.Join(parts, ": ")
			}
		}
		return cause + "; fix the cause and restart kenn-forge", false
	}
	return err.Error(), false
}

func nextSpokeActivationRenewal(
	enrollments *federation.Store, now time.Time,
) time.Duration {
	if enrollments == nil {
		return spokeActivationRetryInterval
	}
	local, ok := enrollments.Local()
	if !ok || !local.ActivationValidUntil.After(now) {
		return spokeActivationRetryInterval
	}
	delay := local.ActivationValidUntil.Sub(now) / 2
	if delay > spokeActivationRenewalInterval {
		return spokeActivationRenewalInterval
	}
	return max(delay, time.Second)
}

func renewFederationSpokeActivation(
	ctx context.Context,
	database *db.DB,
	enrollments *federation.Store,
	credentials *federationauth.Store,
	client *http.Client,
) error {
	local, ok := enrollments.Local()
	if ok && local.State == federation.EnrollmentRevoked {
		// Renewal retries until the cleanup of a recorded revocation succeeds.
		if err := fleetapi.RevokeLocalEnrollment(
			ctx, enrollments, credentials, database, local,
		); err != nil {
			return err
		}
		return errors.Join(errSpokeActivationInactive, errHubRevokedEnrollment)
	}
	if !ok || local.State != federation.EnrollmentActive {
		return errSpokeActivationInactive
	}
	if local.Preparation == nil {
		return errors.New("active sealed fleet spoke enrollment is unavailable")
	}
	credential, ok := credentials.Outbound(local.HubID)
	if !ok || !slices.Contains(credential.Scopes, federationauth.ScopeEnrollmentActivate) {
		return errors.New("fleet spoke hub credential is unavailable")
	}
	validUntil, err := validateAndActivateFederationSpoke(ctx, client, local, credential)
	if errors.Is(err, errHubRevokedEnrollment) {
		// Renewal retries a failed save or cleanup, so the spoke still
		// records the revocation once its stores are writable.
		if revokeErr := fleetapi.RevokeLocalEnrollment(
			ctx, enrollments, credentials, database, local,
		); revokeErr != nil {
			return errors.Join(err, revokeErr)
		}
		return errors.Join(errSpokeActivationInactive, err)
	}
	if err != nil {
		if !isRetryableSpokeActivationError(err) {
			if suspendErr := suspendFederationSpokeActivation(
				ctx, enrollments, credentials, local,
			); suspendErr != nil {
				return errors.Join(err, suspendErr)
			}
			return errors.Join(errSpokeActivationSuspended, err)
		}
		return err
	}
	if err := enrollments.RenewLocalActivationLease(
		ctx, local.EnrollmentID, validUntil,
	); err != nil {
		return fmt.Errorf("persist fleet spoke activation lease: %w", err)
	}
	if err := promoteFederationSpokeCredentialScopes(credentials, local.HubID); err != nil {
		return fmt.Errorf("restore fleet spoke credential scopes: %w", err)
	}
	current, ok := enrollments.Local()
	if !ok || current.EnrollmentID != local.EnrollmentID ||
		current.State != federation.EnrollmentActive ||
		current.ActivationLeaseVersion != federation.ActivationLeaseVersion ||
		!current.ActivationValidUntil.After(time.Now().UTC()) {
		if err := suspendFederationSpokeActivation(
			ctx, enrollments, credentials, local,
		); err != nil {
			return errors.Join(errSpokeActivationSuspended, err)
		}
		return errSpokeActivationSuspended
	}
	return nil
}

func suspendFederationSpokeActivation(
	ctx context.Context,
	enrollments *federation.Store,
	credentials *federationauth.Store,
	local federation.LocalEnrollment,
) error {
	return errors.Join(
		enrollments.InvalidateLocalActivationLease(ctx, local.EnrollmentID),
		credentials.UpdateInboundScopes(
			local.HubID, federationauth.PendingHubToSpokeScopes(),
		),
		credentials.UpdateOutboundScopes(
			local.HubID, federationauth.PendingSpokeToHubScopes(),
		),
	)
}

func doSpokeActivationJSON(client *http.Client, request *http.Request, nodeID, token string, target any) error {
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set(federationauth.NodeIDHeader, nodeID)
	request.Header.Set(providerplane.ProtocolVersionHeader, providerplane.ProtocolVersionHeaderValue())
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	contents, err := io.ReadAll(io.LimitReader(
		response.Body, maxSpokeActivationResponseBytes+1,
	))
	if err != nil {
		return fmt.Errorf("read federation activation response: %w", err)
	}
	if len(contents) > maxSpokeActivationResponseBytes {
		return errors.New("federation activation response is too large")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		if response.StatusCode == http.StatusConflict &&
			strings.Contains(string(contents), "protocolMismatch") {
			return errHubProtocolMismatch
		}
		// The hub reports a revocation the spoke may never have been told
		// of, for example while the hub could not reach it.
		var problem httpapi.ProblemError
		if response.StatusCode == http.StatusForbidden &&
			json.Unmarshal(contents, &problem) == nil &&
			problem.Details["reason"] == "enrollmentRevoked" {
			return errHubRevokedEnrollment
		}
		return &spokeActivationHTTPError{status: response.StatusCode}
	}
	if err := json.Unmarshal(contents, target); err != nil {
		return fmt.Errorf("decode federation activation response: %w", err)
	}
	return nil
}

func spokeActivationHTTPClient(base *http.Client) *http.Client {
	client := &http.Client{Timeout: 10 * time.Second}
	if base != nil {
		*client = *base
		if client.Timeout <= 0 || client.Timeout > 10*time.Second {
			client.Timeout = 10 * time.Second
		}
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	client.Transport = tracing.PeerHTTPTransport(client.Transport)
	return client
}
