package operationapi

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/forge/internal/db"
	ghclient "go.kenn.io/forge/internal/github"
	"go.kenn.io/forge/internal/server/httpapi"
	"go.kenn.io/forge/internal/server/itemapi"
)

func TestProviderUnavailableOnlyOffersSupportedCredentialRecovery(t *testing.T) {
	for _, tc := range []struct {
		kind, host, code string
	}{
		{"github", "github.com", AvailabilityCodeProviderUnavailable},
		{"github", "ghe.example.org", AvailabilityCodeProviderUnavailable},
		{"forgejo", "code.example.org", AvailabilityCodeProviderUnavailable},
		{"bitbucket", "bitbucket.org", AvailabilityCodeProviderUnavailable},
	} {
		t.Run(tc.kind+"/"+tc.host, func(t *testing.T) {
			got := ProviderUnavailable(db.Repo{Platform: tc.kind, PlatformHost: tc.host}, ghclient.ProviderHostOutage{Reason: "no credential is available", MissingCredential: true})
			assert.Equal(t, tc.code, got.Code)
			if tc.host == "github.com" || tc.kind == "forgejo" {
				assert.Contains(t, got.UnavailableReason, "Settings > Accounts")
			} else {
				assert.NotContains(t, got.UnavailableReason, "Settings > Accounts")
			}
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
