package spokeapi

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/forge/internal/config"
)

func TestMobileServerURLs(t *testing.T) {
	t.Parallel()
	hosts := func(values ...string) []config.HostKey {
		keys := make([]config.HostKey, 0, len(values))
		for _, value := range values {
			key, err := config.ParseHostKey(value)
			require.NoError(t, err, value)
			keys = append(keys, key)
		}
		return keys
	}
	for _, tt := range []struct {
		name     string
		bindHost string
		basePath string
		allowed  []config.HostKey
		fleet    string
		want     []string
	}{
		{
			name:     "loopback server behind Tailscale Serve prefers the fleet origin",
			bindHost: "127.0.0.1",
			basePath: "/",
			allowed:  hosts("forge.example.ts.net", "forge.example.ts.net:8091"),
			fleet:    "https://forge.example.ts.net:8091",
			want:     []string{"https://forge.example.ts.net:8091", "https://forge.example.ts.net"},
		},
		{
			name:     "base path is part of every URL",
			bindHost: "127.0.0.1",
			basePath: "/forge/",
			allowed:  hosts("proxy.example.test"),
			want:     []string{"https://proxy.example.test/forge"},
		},
		{
			name:     "directly served hosts keep their configured authority over HTTP",
			bindHost: "0.0.0.0",
			basePath: "/",
			allowed:  hosts("forge.lan", "forge.lan:8091"),
			want:     []string{"http://forge.lan", "http://forge.lan:8091"},
		},
		{
			name:     "a specific bind address is offered last",
			bindHost: "192.0.2.10",
			basePath: "/",
			allowed:  hosts("forge.lan:8091"),
			want:     []string{"http://forge.lan:8091", "http://192.0.2.10:8091"},
		},
		{
			name:     "loopback-only server has nothing a phone can reach",
			bindHost: "127.0.0.1",
			basePath: "/",
			allowed:  hosts("localhost:8091", "[::1]"),
			fleet:    "http://127.0.0.1:8091",
			want:     []string{},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, MobileServerURLs(tt.bindHost, 8091, tt.basePath, tt.allowed, tt.fleet))
		})
	}
}

func TestProviderSettingsRequestBodyEncodesPinnedFilters(t *testing.T) {
	t.Parallel()

	empty := []config.PinnedFilter{}
	emptyBody := providerSettingsRequestBody(UpdateSettingsRequest{PinnedFilters: &empty})
	emptyJSON, err := json.Marshal(emptyBody)
	require.NoError(t, err)
	assert.JSONEq(t, `{"pinned_filters":{"items":[]}}`, string(emptyJSON))

	populated := []config.PinnedFilter{
		{Query: "@acme"},
		{Query: "!@dependabot[bot]", Label: "No bots"},
	}
	popBody := providerSettingsRequestBody(UpdateSettingsRequest{PinnedFilters: &populated})
	popJSON, err := json.Marshal(popBody)
	require.NoError(t, err)
	assert.JSONEq(t, `{"pinned_filters":{"items":[{"query":"@acme"},{"query":"!@dependabot[bot]","label":"No bots"}]}}`, string(popJSON))

	omittedBody := providerSettingsRequestBody(UpdateSettingsRequest{})
	omittedJSON, err := json.Marshal(omittedBody)
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(omittedJSON))
}
