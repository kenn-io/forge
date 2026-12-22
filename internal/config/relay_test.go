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
	cfg.Relays = []Relay{{URL: "https://relay.example.com"}}
	require.NoError(cfg.Save(path))
	loaded, err := Load(path)
	require.NoError(err)
	assert.Equal(cfg.Relays, loaded.Relays)

	cfg.Relays = []Relay{
		{URL: "https://relay-default.example.com"},
		{URL: "https://relay-acme.example.com", Owners: []string{"acme"}},
		{URL: "https://relay-widgets.example.com", Owners: []string{"widgets", "gadgets"}},
	}
	require.NoError(cfg.Save(path))
	loaded, err = Load(path)
	require.NoError(err)
	assert.Equal(cfg.Relays, loaded.Relays)
	cloned := CloneRelays(loaded.Relays)
	require.Len(cloned, 3)
	cloned[1].Owners[0] = "mutated"
	assert.Equal("acme", loaded.Relays[1].Owners[0], "CloneRelays must return detached owner slices")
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
		for _, header := range []string{"[relay]", "[[relay]]"} {
			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(os.WriteFile(path, fmt.Appendf(nil, "%s\nurl = %q\n", header, endpoint), 0o600))
			_, err := Load(path)
			require.Error(err)
		}
	}
	for _, header := range []string{"[relay]", "[[relay]]"} {
		path := filepath.Join(t.TempDir(), "config.toml")
		require.NoError(os.WriteFile(path, fmt.Appendf(nil, "%s\nurl = \"https://relay.example.com\"\npoll_interval = \"15s\"\n", header), 0o600))
		_, err := Load(path)
		require.Error(err, "the relay no longer polls, so a poll interval must be rejected instead of ignored")
	}

	for _, tc := range []struct {
		name string
		toml string
	}{
		{
			name: "legacy relay owners without url",
			toml: "[relay]\nowners = [\"acme\"]\n",
		},
		{
			name: "relay entry missing url",
			toml: "[[relay]]\nowners = [\"acme\"]\n",
		},
		{
			name: "relay entry empty owner",
			toml: "[[relay]]\nurl = \"https://relay-acme.example.com\"\nowners = [\"  \"]\n",
		},
		{
			name: "relay entry repo path in owner",
			toml: "[[relay]]\nurl = \"https://relay-acme.example.com\"\nowners = [\"acme/project\"]\n",
		},
		{
			name: "relay entry wildcard owner",
			toml: "[[relay]]\nurl = \"https://relay-acme.example.com\"\nowners = [\"acme*\"]\n",
		},
		{
			name: "duplicate owner within one relay case-insensitively",
			toml: "[[relay]]\nurl = \"https://relay-acme.example.com\"\nowners = [\"Acme\", \"acme\"]\n",
		},
		{
			name: "duplicate owner across relays case-insensitively",
			toml: "[[relay]]\nurl = \"https://relay-a.example.com\"\nowners = [\"Acme\"]\n[[relay]]\nurl = \"https://relay-b.example.com\"\nowners = [\"acme\"]\n",
		},
		{
			name: "duplicate canonical url across relays",
			toml: "[[relay]]\nurl = \"https://relay.example.com/\"\n[[relay]]\nurl = \"https://RELAY.EXAMPLE.COM:443\"\nowners = [\"acme\"]\n",
		},
		{
			name: "duplicate url across relays",
			toml: "[[relay]]\nurl = \"https://relay.example.com\"\nowners = [\"acme\"]\n[[relay]]\nurl = \"https://relay.example.com\"\nowners = [\"widgets\"]\n",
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
[[relay]]
url = "https://RELAY-DEFAULT.example.com:443/"

[[relay]]
url = "https://relay-acme.example.com/"
owners = [" Acme "]

[[relay]]
url = "http://127.0.0.1:4321"
owners = ["widgets", "gadgets"]
`), 0o600))
	loaded, err := Load(validPath)
	require.NoError(err)
	require.False(loaded.upgradedRelay, "native [[relay]] config needs no upgrade")
	require.Equal([]Relay{
		{URL: "https://relay-default.example.com"},
		{URL: "https://relay-acme.example.com", Owners: []string{"Acme"}},
		{URL: "http://127.0.0.1:4321", Owners: []string{"widgets", "gadgets"}},
	}, loaded.Relays)
}

func TestLoadOrCreateUpgradesLegacyRelayTable(t *testing.T) {
	const terminal = "terminal = {\n font_size=12,\n}\n"
	for _, tc := range []struct{ name, input, want string }{
		{"header comment", "[relay] # private relay\nurl = \"https://relay.example.com/\"", "[[relay]]"},
		{"value comment", "[relay]\nurl='https://relay.example.com' # private relay", "[[relay]]"},
		{"dotted", "relay.url='https://relay.example.com' # private relay", "[[relay]]"},
		{"inline", "relay={url='https://relay.example.com'} # private relay", "relay=[{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			t.Setenv("KENN_FORGE_HOME", t.TempDir())
			path := writeConfig(t, terminal+tc.input+"\n")
			cfg, err := LoadOrCreate(path)
			require.NoError(err)
			assert.Equal([]Relay{{URL: "https://relay.example.com"}}, cfg.Relays)
			assert.False(cfg.upgradedRelay)

			saved, err := os.ReadFile(path)
			require.NoError(err)
			assert.Contains(string(saved), terminal)
			assert.Contains(string(saved), "# private relay")
			assert.Contains(string(saved), tc.want)
			assert.NotContains(string(saved), "\n[relay]\n")

			reloaded, err := Load(path)
			require.NoError(err)
			assert.False(reloaded.upgradedRelay)
			assert.Equal(cfg.Relays, reloaded.Relays)
		})
	}
}

func TestLoadOrCreateDropsDisabledLegacyRelayTable(t *testing.T) {
	for _, body := range []string{"[relay]\nurl = \"\"\n", "[relay]\n"} {
		t.Run(body, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			t.Setenv("KENN_FORGE_HOME", t.TempDir())
			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(os.WriteFile(path, []byte(body), 0o600))

			cfg, err := LoadOrCreate(path)
			require.NoError(err)
			assert.Empty(cfg.Relays)

			saved, err := os.ReadFile(path)
			require.NoError(err)
			assert.NotContains(string(saved), "[relay]")

			reloaded, err := Load(path)
			require.NoError(err)
			assert.False(reloaded.upgradedRelay)
			assert.Empty(reloaded.Relays)
		})
	}
}

func TestLoadAcceptsLegacyRelayWithoutSaving(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config.toml")
	original := "[relay]\nurl = \"https://relay.example.com\"\n"
	require.NoError(os.WriteFile(path, []byte(original), 0o600))

	cfg, err := Load(path)
	require.NoError(err)
	assert.Equal([]Relay{{URL: "https://relay.example.com"}}, cfg.Relays)
	assert.True(cfg.upgradedRelay)

	saved, err := os.ReadFile(path)
	require.NoError(err)
	assert.Equal(original, string(saved), "only daemon startup rewrites the file")
}
