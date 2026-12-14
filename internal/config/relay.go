package config

import (
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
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

// EffectiveRelays returns all configured relays from [relay] and [[relays]]
// with cloned owner slices. Returns nil when no relays are configured.
func (c *Config) EffectiveRelays() []Relay {
	if c == nil {
		return nil
	}
	var out []Relay
	if c.Relay.URL != "" {
		out = append(out, Relay{URL: c.Relay.URL, Owners: slices.Clone(c.Relay.Owners)})
	}
	for _, r := range c.Relays {
		if r.URL != "" {
			out = append(out, Relay{URL: r.URL, Owners: slices.Clone(r.Owners)})
		}
	}
	return out
}

func (c *Config) validateRelays() error {
	if err := c.Relay.validate("relay"); err != nil {
		return err
	}
	seenURLs := make(map[string]struct{}, len(c.Relays)+1)
	seenOwners := make(map[string]struct{})
	record := func(prefix string, r Relay) error {
		if _, dup := seenURLs[r.URL]; dup {
			return fmt.Errorf("config: %s: duplicate relay url %q", prefix, r.URL)
		}
		seenURLs[r.URL] = struct{}{}
		for _, owner := range r.Owners {
			lower := strings.ToLower(owner)
			if _, dup := seenOwners[lower]; dup {
				return fmt.Errorf("config: %s: duplicate relay owner %q", prefix, owner)
			}
			seenOwners[lower] = struct{}{}
		}
		return nil
	}
	if c.Relay.URL != "" {
		if err := record("relay", c.Relay); err != nil {
			return err
		}
	}
	for i := range c.Relays {
		prefix := fmt.Sprintf("relays[%d]", i)
		c.Relays[i].URL = strings.TrimSpace(c.Relays[i].URL)
		if c.Relays[i].URL == "" {
			return fmt.Errorf("config: %s: url is required", prefix)
		}
		if err := c.Relays[i].validate(prefix); err != nil {
			return err
		}
		if err := record(prefix, c.Relays[i]); err != nil {
			return err
		}
	}
	return nil
}
