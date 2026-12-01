package operationapi

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/itemapi"
)

func TestProviderUnavailableOnlyOffersSupportedCredentialRecovery(t *testing.T) {
	for _, tc := range []struct {
		kind, host string
		want       bool
	}{
		{"github", "github.com", true},
		{"bitbucket", "bitbucket.org", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			got := ProviderUnavailable(db.Repo{Platform: tc.kind, PlatformHost: tc.host}, ghclient.ProviderHostOutage{Reason: "no credential is available", MissingCredential: true})
			assert.Equal(t, tc.want, strings.Contains(got.UnavailableReason, "Settings > Accounts"))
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
