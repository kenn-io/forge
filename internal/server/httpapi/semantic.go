package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"go.kenn.io/forge/internal/semantic"
)

const (
	SemanticSearchStartFailure = "Search by meaning couldn't start. Turn it off and on to try again, or check Forge's log."
	// SemanticSearchOffReason marks a semantic list request that can't run until
	// search by meaning is turned on in Settings, so clients can offer Set up.
	SemanticSearchOffReason         = "semanticSearchOff"
	SemanticSearchUnavailableReason = "semanticSearchUnavailable"
)

// SemanticSearchAvailable validates a list request that ranks by meaning: it
// needs q and an embedding index on this node.
func SemanticSearchAvailable(q string, indexed, failed bool) error {
	if strings.TrimSpace(q) == "" {
		return Validation("query.q", "semantic ranking requires q")
	}
	if failed {
		return NewProblem(http.StatusServiceUnavailable, CodeServiceUnavailable, SemanticSearchStartFailure, map[string]any{"reason": SemanticSearchUnavailableReason})
	}
	if !indexed {
		return semanticSearchOff()
	}
	return nil
}

// SemanticSearchFailed reports a ranking failure, such as an unreachable
// embedding endpoint, without echoing endpoint details to the client.
func SemanticSearchFailed(err error) error {
	slog.Warn("semantic search failed", "err", err)
	if errors.Is(err, semantic.ErrModelUnavailable) {
		return NewProblem(http.StatusServiceUnavailable, CodeServiceUnavailable, semantic.ModelReason(err), map[string]any{"reason": SemanticSearchUnavailableReason})
	}
	return ServiceUnavailable("Search by meaning failed. Check that its model is running, or open Search by meaning in Settings.")
}

func semanticSearchOff() error {
	return NewProblem(
		http.StatusServiceUnavailable, CodeServiceUnavailable,
		"Search by meaning is off. Turn it on in Settings.",
		map[string]any{"reason": SemanticSearchOffReason},
	)
}
