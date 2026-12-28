package github

import "net/http"

// WrapQuotaTransportForTest exposes quotaTransport to external github_test
// tests without widening the production API.
func WrapQuotaTransportForTest(
	base http.RoundTripper,
	registry *QuotaRegistry,
	identity IdentityKey,
	resource QuotaResource,
) http.RoundTripper {
	return &quotaTransport{
		base:     base,
		registry: registry,
		identity: identity,
		resource: resource,
	}
}
