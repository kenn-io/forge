package kata

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadCatalogMapsEntries(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_PROD_TOKEN", "prod-secret")
	const cfg = `
active_daemon = "prod"

[[daemon]]
name = "local"
local = true

[[daemon]]
name = "prod"
url = "https://kata.example.com"
token_env = "KATA_PROD_TOKEN"
allow_insecure = true
`
	writeCatalog(t, home, cfg)

	catalog, err := LoadCatalog()
	require.NoError(err)

	assert.Equal("kata catalog", catalog.Source)
	require.Len(catalog.Daemons, 2)
	assert.Equal(Daemon{ID: "local", Local: true}, catalog.Daemons[0])
	assert.Equal(Daemon{
		ID:            "prod",
		URL:           "https://kata.example.com",
		TokenEnv:      "KATA_PROD_TOKEN",
		Default:       true,
		AllowInsecure: true,
	}, catalog.Daemons[1])
}

func TestLoadCatalogFallsBackToLocal(t *testing.T) {
	tests := []struct {
		name string
		body string // empty means no config file
	}{
		{name: "missing file"},
		{name: "no daemon tables", body: "active_daemon = \"\"\n[storage]\ndsn = \"x\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)

			home := t.TempDir()
			t.Setenv("KATA_HOME", home)
			if tt.body != "" {
				writeCatalog(t, home, tt.body)
			}

			catalog, err := LoadCatalog()
			require.NoError(err)

			assert.Equal("kata runtime dir", catalog.Source)
			assert.Equal([]Daemon{{ID: "local", Local: true}}, catalog.Daemons)
		})
	}
}

func TestLoadCatalogRemoteOnlyGainsNoLocal(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeCatalog(t, home, "[[daemon]]\nname=\"prod\"\nurl=\"https://kata.example.com\"\n")

	catalog, err := LoadCatalog()
	require.NoError(err)

	assert.Equal("kata catalog", catalog.Source)
	require.Len(catalog.Daemons, 1)
	assert.Equal("prod", catalog.Daemons[0].ID)
}

func TestLoadCatalogRejectsDuplicateNames(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	body := "[[daemon]]\nname=\"x\"\nlocal=true\n[[daemon]]\nname=\"x\"\nlocal=true\n"
	writeCatalog(t, home, body)

	_, err := LoadCatalog()

	require.Error(err)
	assert.Contains(err.Error(), "duplicate")
}

func TestLoadCatalogRejectsMissingName(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	body := "[[daemon]]\nlocal = true\n"
	writeCatalog(t, home, body)

	_, err := LoadCatalog()

	require.Error(err)
	assert.Contains(err.Error(), "name is required")
}

func TestLoadCatalogRejectsWhitespaceOnlyName(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	body := "[[daemon]]\nname = \"   \"\nlocal = true\n"
	writeCatalog(t, home, body)

	_, err := LoadCatalog()

	require.Error(err)
	assert.Contains(err.Error(), "name is required")
}

func TestLoadCatalogTrimsDaemonFields(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeCatalog(t, home, `
active_daemon = "  remote  "

[[daemon]]
name = "  remote  "
url = "  https://kata.example.test  "
token = "  target-token  "
`)

	catalog, err := LoadCatalog()
	require.NoError(err)
	require.Len(catalog.Daemons, 1)

	assert.Equal("remote", catalog.Daemons[0].ID)
	assert.Equal("https://kata.example.test", catalog.Daemons[0].URL)
	assert.Equal("target-token", catalog.Daemons[0].Token)
	assert.True(catalog.Daemons[0].Default)
}

func TestLoadCatalogTrimsDaemonTokenEnv(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	t.Setenv("KATA_WORK_TOKEN", "secret-from-env")
	writeCatalog(t, home, `
[[daemon]]
name = "work"
url = "https://kata.example.test"
token_env = "  KATA_WORK_TOKEN  "
`)

	catalog, err := LoadCatalog()
	require.NoError(err)
	require.Len(catalog.Daemons, 1)

	assert.Empty(catalog.Daemons[0].Token)
	assert.Equal("KATA_WORK_TOKEN", catalog.Daemons[0].TokenEnv)
}

func TestLoadCatalogLocalEntryIsTokenless(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	writeCatalog(t, home, `
[[daemon]]
name = "local"
local = true
token = "ignored"
token_env = "IGNORED"
`)

	catalog, err := LoadCatalog()
	require.NoError(err)
	require.Len(catalog.Daemons, 1)

	assert.True(catalog.Daemons[0].Local)
	assert.Empty(catalog.Daemons[0].Token)
	assert.Empty(catalog.Daemons[0].TokenEnv)
}

func TestLoadCatalogRejectsNeitherLocalNorURL(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	body := "[[daemon]]\nname = \"x\"\n"
	writeCatalog(t, home, body)

	_, err := LoadCatalog()

	require.Error(err)
	assert.Contains(err.Error(), "local or url")
}

func TestLoadCatalogRejectsBothLocalAndURL(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	body := "[[daemon]]\nname = \"x\"\nlocal = true\nurl = \"https://x.example\"\n"
	writeCatalog(t, home, body)

	_, err := LoadCatalog()

	require.Error(err)
	assert.Contains(err.Error(), "local or url")
}

func TestLoadCatalogRejectsTokenAndTokenEnv(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	body := "[[daemon]]\nname = \"x\"\nurl = \"https://x.example\"\ntoken = \"t\"\ntoken_env = \"E\"\n"
	writeCatalog(t, home, body)

	_, err := LoadCatalog()

	require.Error(err)
	assert.Contains(err.Error(), "mutually exclusive")
}

func TestLoadCatalogRejectsActiveNotInCatalog(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	home := t.TempDir()
	t.Setenv("KATA_HOME", home)
	body := "active_daemon=\"missing\"\n[[daemon]]\nname=\"x\"\nlocal=true\n"
	writeCatalog(t, home, body)

	_, err := LoadCatalog()

	require.Error(err)
	assert.Contains(err.Error(), "active_daemon")
}

func writeCatalog(t *testing.T, home string, body string) {
	t.Helper()

	require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(body), 0o600))
}
