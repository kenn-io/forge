package config

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
	"go.kenn.io/kit/secretref"
)

// Remote is the client destination. Daemon listeners and provider credentials
// are independent of this table.
type Remote struct {
	URL                string   `toml:"url" json:"url"`
	Token              string   `toml:"token,omitempty" json:"token,omitempty"`
	TokenFile          string   `toml:"token_file,omitempty" json:"token_file,omitempty"`
	TokenEnv           string   `toml:"token_env,omitempty" json:"token_env,omitempty"`
	AllowInsecure      bool     `toml:"allow_insecure,omitempty" json:"allow_insecure"`
	Certificate        string   `toml:"certificate,omitempty" json:"certificate,omitempty"`
	CredentialProvider []string `toml:"credential_provider,omitempty" json:"credential_provider,omitempty"`
}

var (
	remoteEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	bearerToken   = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)
)

func ValidateRemoteToken(token string) error {
	if !bearerToken.MatchString(token) {
		return errors.New("remote: expected a non-empty bearer token")
	}
	return nil
}

func (r Remote) Validate() error {
	u, err := url.Parse(r.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") ||
		u.User != nil || strings.ContainsAny(r.URL, "?#") {
		return errors.New("remote: expected an HTTP(S) URL without user info, query or fragment")
	}
	if _, err := ParseHostKey(u.Host); err != nil {
		return errors.New("remote: invalid host or port")
	}
	prefix := strings.TrimSuffix(u.EscapedPath(), "/")
	if !validBasePathRe.MatchString(prefix+"/") || (prefix != "" && path.Clean(prefix) != prefix) {
		return errors.New("remote: invalid base path")
	}
	if u.Scheme == "http" && !r.AllowInsecure && !IsLoopbackHostname(u.Hostname()) {
		return errors.New("remote: use HTTPS or explicitly set allow_insecure for plain HTTP")
	}
	if r.Certificate != "" {
		if u.Scheme != "https" {
			return errors.New("remote: certificate requires HTTPS")
		}
		if _, err := r.CertificatePool(); err != nil {
			return err
		}
	}
	secret := r.Secret("")
	if secret.Validate() != nil || (r.CredentialProvider != nil && !secret.IsZero()) {
		return errors.New("remote: select only one of token, token_file, token_env or credential_provider")
	}
	if r.Token != "" {
		if err := ValidateRemoteToken(r.Token); err != nil {
			return err
		}
	}
	if r.TokenEnv != "" && (!remoteEnvName.MatchString(r.TokenEnv) || IsTmuxNonSecretEnvVar(r.TokenEnv)) {
		return errors.New("remote: token_env must name a dedicated environment variable")
	}
	if strings.TrimSpace(r.TokenFile) != r.TokenFile || strings.ContainsAny(r.TokenFile, "\x00\r\n") {
		return errors.New("remote: invalid token_file")
	}
	if argv := r.CredentialProvider; argv != nil {
		if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
			return errors.New("remote: credential_provider needs an executable")
		}
		for _, arg := range argv {
			if strings.ContainsRune(arg, 0) {
				return errors.New("remote: credential_provider arguments cannot contain NUL")
			}
		}
	}
	return nil
}

// CertificatePool uses only the supplied trust anchors. pem.Decode can skip
// malformed blocks, so isolate each block before decoding it.
func (r Remote) CertificatePool() (*x509.CertPool, error) {
	const begin, end = "-----BEGIN CERTIFICATE-----", "-----END CERTIFICATE-----"
	invalid := errors.New("remote: certificate must contain only valid PEM X.509 certificates")
	pool := x509.NewCertPool()
	data := strings.TrimSpace(r.Certificate)
	for {
		body, rest, ok := strings.Cut(data, end)
		if !ok || !strings.HasPrefix(body, begin) || strings.Count(body, "-----BEGIN ") != 1 {
			return nil, invalid
		}
		block, _ := pem.Decode([]byte(body + end))
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, invalid
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, invalid
		}
		pool.AddCert(cert)
		data = strings.TrimSpace(rest)
		if data == "" {
			return pool, nil
		}
	}
}

func (r Remote) Secret(configPath string) secretref.Ref {
	return secretref.Ref{Value: r.Token, Env: r.TokenEnv, File: normalizeTokenFilePath(filepath.Dir(configPath), r.TokenFile)}
}

func checkRemoteKeys(meta toml.MetaData) error {
	for _, key := range meta.Undecoded() {
		if len(key) > 0 && strings.EqualFold(key[0], "remote") {
			return errors.New("remote: unknown configuration field")
		}
	}
	return nil
}

// LoadRemote reads only client settings, without resolving a local data
// directory or applying daemon environment overrides. On a validation
// error it returns the decoded remote so callers can identify its URL.
func LoadRemote(path string) (*Remote, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeRemote(data)
}

func decodeRemote(data []byte) (*Remote, error) {
	var file struct {
		Remote *Remote `toml:"remote"`
	}
	meta, err := toml.Decode(string(data), &file)
	if err != nil {
		return file.Remote, errors.New("cannot parse Forge configuration")
	}
	if err := checkRemoteKeys(meta); err != nil {
		return file.Remote, err
	}
	if file.Remote != nil {
		return file.Remote, file.Remote.Validate()
	}
	return nil, nil
}

// SaveRemote replaces just the remote table, including explicitly written
// zero values. A nil remote removes it, even if its settings are invalid.
func SaveRemote(path string, remote *Remote) error {
	if remote != nil {
		if err := remote.Validate(); err != nil {
			return err
		}
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var raw table
	if _, err := toml.Decode(string(data), &raw); err != nil {
		return errors.New("cannot parse Forge configuration")
	}
	old := field(raw, "remote")
	if old == nil && remote == nil {
		return nil
	}
	values, err := configValues(configFile{Remote: remote})
	if err != nil {
		return err
	}
	bom := []byte("\ufeff")
	content := bytes.TrimPrefix(data, bom)
	edited, err := editSetting(content, keyPath{"remote"}, old, values["remote"])
	if err != nil {
		return err
	}
	if len(content) != len(data) {
		edited = append(bom, edited...)
	}
	if _, err := decodeRemote(edited); err != nil {
		return err
	}
	return publishConfig(path, edited)
}
