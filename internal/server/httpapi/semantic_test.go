package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/semantic"
)

func TestSemanticSearchFailureHidesEndpoint(t *testing.T) {
	err := SemanticSearchFailed(errors.New("private endpoint"))
	var problem *ProblemError
	require.ErrorAs(t, err, &problem)
	assert.Equal(t, http.StatusServiceUnavailable, problem.Status)
	assert.NotContains(t, problem.Detail, "private endpoint")
	assert.Nil(t, problem.Details["reason"])
}

func TestSemanticSearchOffCarriesReason(t *testing.T) {
	err := SemanticSearchAvailable("search", false, false)
	var problem *ProblemError
	require.ErrorAs(t, err, &problem)
	assert.Equal(t, http.StatusServiceUnavailable, problem.Status)
	assert.Equal(t, SemanticSearchOffReason, problem.Details["reason"])
	require.NoError(t, SemanticSearchAvailable("search", true, false))
}

func TestSemanticSearchMissingModelReportsUnavailable(t *testing.T) {
	cause := fmt.Errorf("semantic: embed query: encode batch at 0: local embeddings: %w: %w", semantic.ErrModelUnavailable, errors.New("files missing"))
	err := SemanticSearchFailed(cause)
	var problem *ProblemError
	require.ErrorAs(t, err, &problem)
	assert.Equal(t, http.StatusServiceUnavailable, problem.Status)
	assert.Equal(t, SemanticSearchUnavailableReason, problem.Details["reason"])
	assert.Equal(t, semantic.ModelReason(cause), problem.Detail)
}
