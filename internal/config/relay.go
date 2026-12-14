package config

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Relay configures one optional activity relay subscription. When Owners is
// non-empty, the relay handles only repositories belonging to those GitHub
// owners; otherwise it handles any owner not assigned to another relay.
// Changing relays requires a daemon restart.
type Relay struct {
	URL    string   `toml:"url,omitempty"`
	Owners []string `toml:"owners,omitempty"`
}

func (r *Relay) Validate() error {
	return r.validate("relay")
}

func (r *Relay) validate(prefix string) error {
	r.URL = strings.TrimSpace(r.URL)
	if r.URL == "" {
		if len(r.Owners) > 0 {
			return fmt.Errorf("config: %s.url is required when owners is set", prefix)
		}
		return nil
	}
	endpoint, err := url.Parse(r.URL)
	if err != nil || endpoint.Host == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" ||
		(endpoint.Path != "" && endpoint.Path != "/") {
		return fmt.Errorf("config: %s.url must be an origin without credentials, path, query, or fragment", prefix)
	}
	scheme := strings.ToLower(endpoint.Scheme)
	host := strings.ToLower(endpoint.Hostname())
	ip := net.ParseIP(host)
	if ip != nil {
		host = ip.String()
	}
	if scheme != "https" && (scheme != "http" || !ip.IsLoopback()) {
		return fmt.Errorf("config: %s.url requires HTTPS, except on a loopback address", prefix)
	}
	port := endpoint.Port()
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	switch {
	case port != "":
		r.URL = scheme + "://" + net.JoinHostPort(host, port)
	case strings.Contains(host, ":"):
		r.URL = scheme + "://[" + host + "]"
	default:
		r.URL = scheme + "://" + host
	}
	seenOwners := make(map[string]struct{}, len(r.Owners))
	for i := range r.Owners {
		owner := strings.TrimSpace(r.Owners[i])
		if owner == "" {
			return fmt.Errorf("config: %s.owners[%d]: owner is required", prefix, i)
		}
		if strings.Contains(owner, "/") || strings.ContainsAny(owner, "*?[ \t\r\n") {
			return fmt.Errorf("config: %s.owners[%d]: owner must be one exact GitHub owner", prefix, i)
		}
		lower := strings.ToLower(owner)
		if _, dup := seenOwners[lower]; dup {
			return fmt.Errorf("config: %s.owners[%d]: duplicate owner %q", prefix, i, owner)
		}
		seenOwners[lower] = struct{}{}
		r.Owners[i] = owner
	}
	return nil
}

// CloneRelays returns a deep copy of relays (or nil when empty).
func CloneRelays(relays []Relay) []Relay {
	if len(relays) == 0 {
		return nil
	}
	out := slices.Clone(relays)
	for i := range out {
		out[i].Owners = slices.Clone(out[i].Owners)
	}
	return out
}

// upgradeLegacyRelay converts an older single-table [relay] section into a
// [[relay]] array-of-tables entry so existing configs load and save cleanly
// under the unified [[relay]] schema. An empty [relay] table (or one with only
// an empty url = "") is removed because that previously disabled the relay.
func upgradeLegacyRelay(data string) (string, bool, error) {
	if !strings.Contains(data, "relay") {
		return data, false, nil
	}
	doc := make(map[string]any)
	if _, err := toml.Decode(data, &doc); err != nil {
		return data, false, err
	}
	table, ok := doc["relay"].(map[string]any)
	if !ok {
		return data, false, nil
	}
	if isDisabledLegacyRelay(table) {
		delete(doc, "relay")
	} else {
		doc["relay"] = []map[string]any{table}
	}
	var out bytes.Buffer
	if err := toml.NewEncoder(&out).Encode(doc); err != nil {
		return data, false, err
	}
	return out.String(), true, nil
}

func isDisabledLegacyRelay(table map[string]any) bool {
	if len(table) == 0 {
		return true
	}
	if len(table) == 1 {
		if rawURL, ok := table["url"].(string); ok && strings.TrimSpace(rawURL) == "" {
			return true
		}
	}
	return false
}

func (c *Config) validateRelays() error {
	seenURLs := make(map[string]struct{}, len(c.Relays))
	seenOwners := make(map[string]struct{})
	for i := range c.Relays {
		prefix := fmt.Sprintf("relay[%d]", i)
		c.Relays[i].URL = strings.TrimSpace(c.Relays[i].URL)
		if c.Relays[i].URL == "" {
			return fmt.Errorf("config: %s: url is required", prefix)
		}
		if err := c.Relays[i].validate(prefix); err != nil {
			return err
		}
		if _, dup := seenURLs[c.Relays[i].URL]; dup {
			return fmt.Errorf("config: %s: duplicate relay url %q", prefix, c.Relays[i].URL)
		}
		seenURLs[c.Relays[i].URL] = struct{}{}
		for _, owner := range c.Relays[i].Owners {
			lower := strings.ToLower(owner)
			if _, dup := seenOwners[lower]; dup {
				return fmt.Errorf("config: %s: duplicate relay owner %q", prefix, owner)
			}
			seenOwners[lower] = struct{}{}
		}
	}
	return nil
}
