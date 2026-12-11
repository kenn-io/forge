package operationapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/forge/internal/db"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/itemapi"
	"go.kenn.io/forge/internal/tokenauth"
)

func TestMissingCredentialConnectability(t *testing.T) {
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"github.com", true},
		{"github.example.com", false},
	} {
		t.Run(tc.host, func(t *testing.T) {
			gate := WriteCredentialGateFromError(tc.host, tokenauth.ErrMissingToken)
			assert.Equal(t, tc.want, gate.Connectable)
			availability := DeriveOperationAvailabilityWithContext(descCreateIssue, httpapi.ProviderCapabilitiesResponse{IssueMutation: true}, db.Repo{}, RateLimitAvailability{}, gate, OperationAvailabilityContext{})
			assert.Equal(t, tc.want, availability.Connectable)
		})
	}
}

func TestIssueStateAvailabilityRequiresStateMutation(t *testing.T) {
	caps := httpapi.ProviderCapabilitiesResponse{IssueMutation: true}
	for _, op := range []OperationDescriptor{descCloseIssue, descReopenIssue} {
		got := DeriveOperationAvailabilityWithContext(op, caps, db.Repo{}, RateLimitAvailability{}, WriteCredentialGate{}, OperationAvailabilityContext{})
		assert.False(t, got.Available)
		assert.Equal(t, itemapi.CapabilityStateMutation, got.RequiredCapability)
	}
	got := DeriveOperationAvailabilityWithContext(descCreateIssue, caps, db.Repo{}, RateLimitAvailability{}, WriteCredentialGate{}, OperationAvailabilityContext{})
	assert.True(t, got.Available)
}
