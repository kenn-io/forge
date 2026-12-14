package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRelayConfigRoundTrip(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(os.WriteFile(path, []byte(""), 0o600))
	cfg, err := Load(path)
	require.NoError(err)
	cfg.Relay = Relay{URL: "https://relay.example.com"}
	require.NoError(cfg.Save(path))
	loaded, err := Load(path)
	require.NoError(err)
	assert.Equal(cfg.Relay, loaded.Relay)
	assert.Empty(loaded.Relays)

	cfg.Relay = Relay{URL: "https://relay-default.example.com"}
	cfg.Relays = []Relay{
		{URL: "https://relay-acme.example.com", Owners: []string{"acme"}},
		{URL: "https://relay-widgets.example.com", Owners: []string{"widgets", "gadgets"}},
	}
	require.NoError(cfg.Save(path))
	loaded, err = Load(path)
	require.NoError(err)
	assert.Equal(cfg.Relay, loaded.Relay)
	assert.Equal(cfg.Relays, loaded.Relays)
	effective := loaded.EffectiveRelays()
	require.Len(effective, 3)
	effective[1].Owners[0] = "mutated"
	assert.Equal("acme", loaded.Relays[0].Owners[0], "EffectiveRelays must return cloned owner slices")
}

func TestRelayConfigValidation(t *testing.T) {
	require := require.New(t)
	t.Parallel()
	for _, endpoint := range []string{"https://relay.example.com", "http://127.0.0.1:4321", "http://[::1]:4321"} {
		cfg := Relay{URL: endpoint}
		require.NoError(cfg.Validate())
	}
	for _, endpoint := range []string{
		"http://relay.example.com", "https://user:secret@relay.example.com",
		"https://relay.example.com/path", "https://relay.example.com?token=secret",
	} {
		cfg := Relay{URL: endpoint}
		require.Error(cfg.Validate())
		path := filepath.Join(t.TempDir(), "config.toml")
		require.NoError(os.WriteFile(path, fmt.Appendf(nil, "[relay]\nurl = %q\n", endpoint), 0o600))
		_, err := Load(path)
		require.Error(err)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(os.WriteFile(path, []byte("[relay]\nurl = \"https://relay.example.com\"\npoll_interval = \"15s\"\n"), 0o600))
	_, err := Load(path)
	require.Error(err, "the relay no longer polls, so a poll interval must be rejected instead of ignored")

	for _, tc := range []struct {
		name string
		toml string
	}{
		{
			name: "relay owners without url",
			toml: "[relay]\nowners = [\"acme\"]\n",
		},
		{
			name: "relays entry missing url",
			toml: "[[relays]]\nowners = [\"acme\"]\n",
		},
		{
			name: "relays entry empty owner",
			toml: "[[relays]]\nurl = \"https://relay-acme.example.com\"\nowners = [\"  \"]\n",
		},
		{
			name: "relays entry repo path in owner",
			toml: "[[relays]]\nurl = \"https://relay-acme.example.com\"\nowners = [\"acme/project\"]\n",
		},
		{
			name: "relays entry wildcard owner",
			toml: "[[relays]]\nurl = \"https://relay-acme.example.com\"\nowners = [\"acme*\"]\n",
		},
		{
			name: "duplicate owner within one relay case-insensitively",
			toml: "[[relays]]\nurl = \"https://relay-acme.example.com\"\nowners = [\"Acme\", \"acme\"]\n",
		},
		{
			name: "duplicate owner across relays case-insensitively",
			toml: "[[relays]]\nurl = \"https://relay-a.example.com\"\nowners = [\"Acme\"]\n[[relays]]\nurl = \"https://relay-b.example.com\"\nowners = [\"acme\"]\n",
		},
		{
			name: "duplicate owner between relay and relays",
			toml: "[relay]\nurl = \"https://relay-a.example.com\"\nowners = [\"acme\"]\n[[relays]]\nurl = \"https://relay-b.example.com\"\nowners = [\"ACME\"]\n",
		},
		{
			name: "duplicate url between relay and relays",
			toml: "[relay]\nurl = \"https://relay.example.com/\"\n[[relays]]\nurl = \"https://RELAY.EXAMPLE.COM:443\"\nowners = [\"acme\"]\n",
		},
		{
			name: "duplicate url across relays",
			toml: "[[relays]]\nurl = \"https://relay.example.com\"\nowners = [\"acme\"]\n[[relays]]\nurl = \"https://relay.example.com\"\nowners = [\"widgets\"]\n",
		},
		{
			name: "poll interval in relays",
			toml: "[[relays]]\nurl = \"https://relay.example.com\"\npoll_interval = \"15s\"\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfgPath := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(os.WriteFile(cfgPath, []byte(tc.toml), 0o600))
			_, err := Load(cfgPath)
			require.Error(err)
		})
	}

	validPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(os.WriteFile(validPath, []byte(`
[relay]
url = "https://RELAY-DEFAULT.example.com:443/"

[[relays]]
url = "https://relay-acme.example.com/"
owners = [" Acme "]

[[relays]]
url = "http://127.0.0.1:4321"
owners = ["widgets", "gadgets"]
`), 0o600))
	loaded, err := Load(validPath)
	require.NoError(err)
	require.Equal([]Relay{
		{URL: "https://relay-default.example.com"},
		{URL: "https://relay-acme.example.com", Owners: []string{"Acme"}},
		{URL: "http://127.0.0.1:4321", Owners: []string{"widgets", "gadgets"}},
	}, loaded.EffectiveRelays())
}
