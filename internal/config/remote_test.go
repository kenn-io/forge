package config

import (
	"encoding/pem"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemoteConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg, err := Default()
	require.NoError(t, err)
	cfg.Remote = &Remote{URL: "http://forge.example.test/base", TokenEnv: "FORGE_BEARER", AllowInsecure: true}
	require.NoError(t, cfg.Save(path))
	loaded, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, cfg.Remote, loaded.Remote)
	assert.Contains(t, loaded.TokenEnvNames(), "FORGE_BEARER")

	server := httptest.NewTLSServer(nil)
	t.Cleanup(server.Close)
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	loaded.Remote = &Remote{URL: server.URL, Certificate: cert + cert, CredentialProvider: []string{"get-token", "one argument"}}
	require.NoError(t, loaded.Save(path))
	got, err := LoadRemote(path)
	require.NoError(t, err)
	assert.Equal(t, loaded.Remote, got)
}

func TestRemoteValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, tc := range []struct{ input, problem string }{
		{"", "URL"},
		{"url = 'https://'", "host"},
		{"url = 'https://forge.example.test:65536'", "port"},
		{"url = 'https://user@forge.example.test'", "user info"},
		{"url = 'https://forge.example.test?token=x'", "query"},
		{"url = 'https://forge.example.test#fragment'", "fragment"},
		{"url = 'https://forge.example.test/api/../base'", "base path"},
		{"url = 'https://forge.example.test/%2e%2e'", "base path"},
		{"url = 'http://192.0.2.1'\ntoken = 'test'", "allow_insecure"},
		{"url = 'http://127.0.0.1'\ncertificate = 'invalid'", "requires HTTPS"},
		{"url = 'https://forge.example.test'\ntoken_env = 'PATH'", "token_env"},
		{"url = 'https://forge.example.test'\ntoken = 'a b'", "bearer token"},
		{"url = 'https://forge.example.test'\ncredential_provider = []", "executable"},
		{"url = 'https://forge.example.test'\ncredential_provider = ['helper']\ntoken = 'x'", "select only one"},
		{"url = 'https://forge.example.test'\ntoken_env = 'TOKEN'\ntoken_file = 'token'", "select only one"},
		{"url = 'https://forge.example.test'\ncertifcate = 'broken'", "unknown"},
	} {
		require.NoError(t, os.WriteFile(path, []byte("[remote]\n"+tc.input+"\n"), 0o600))
		_, err := Load(path)
		require.ErrorContains(t, err, tc.problem, tc.input)
	}
	require.NoError(t, (Remote{URL: "http://[::1]:8443", Token: "test"}).Validate())
}

func TestRemoteRejectsMixedPEM(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	t.Cleanup(server.Close)
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}))
	key := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("test")}))
	for _, bad := range []string{key, key + cert, cert + key, "junk\n" + cert, cert + "junk", "-----BEGIN CERTIFICATE-----\n" + cert, "-----BEGIN CERTIFICATE-----\neA==\n-----END CERTIFICATE-----"} {
		assert.ErrorContains(t, (Remote{URL: server.URL, Certificate: bad}).Validate(), "PEM")
	}
}

func TestRemoteLocalClientValidation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	for _, setting := range []string{
		"token = 'test'\ntoken_env = 'FORGE_BEARER'",
		"credential_provider = 'helper'",
		"certifcate = 'typo'",
	} {
		data := []byte("base_path = '/local'\n[remote]\nurl = 'https://forge.example.test'\n" + setting + "\n")
		require.NoError(t, os.WriteFile(path, data, 0o600))
		cfg, err := LoadForLocalClient(path)
		require.NoError(t, err, setting)
		assert.Equal(t, "/local/", cfg.BasePath)
		_, err = LoadRemote(path)
		require.Error(t, err, setting)
	}

	require.NoError(t, os.WriteFile(path, []byte("base_path = 'invalid path'\n[remote]\ncertificate = 'broken'\n"), 0o600))
	_, err := LoadForLocalClient(path)
	require.ErrorContains(t, err, "base_path")
}
