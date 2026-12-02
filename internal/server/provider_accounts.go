package server

import (
	"context"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/server/accountsapi"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

func (s *Server) providerAccounts() ([]accountsapi.Account, string) {
	s.cfgMu.Lock()
	if s.cfg == nil {
		s.cfgMu.Unlock()
		return []accountsapi.Account{}, ""
	}
	accounts := []accountsapi.Account{}
	dataDir := s.cfg.DataDir
	seen := map[string]bool{}
	add := func(kind, host string) {
		key := kind + "\x00" + host
		if seen[key] {
			return
		}
		seen[key] = true
		accounts = append(accounts, accountsapi.Account{Kind: kind, Host: host})
	}
	add("github", platform.DefaultGitHubHost)
	for _, p := range s.cfg.Platforms {
		add(p.Type, p.Host)
	}
	for _, r := range s.cfg.Repos {
		add(r.PlatformOrDefault(), r.PlatformHostOrDefault())
	}
	if s.syncer != nil {
		for _, provider := range s.syncer.Registry().Providers() {
			add(string(provider.Platform()), provider.Host())
		}
	}
	s.cfgMu.Unlock()
	for i := range accounts {
		if s.syncer != nil {
			_, err := s.syncer.Registry().Provider(platform.Kind(accounts[i].Kind), accounts[i].Host)
			registered := err == nil
			if registered && s.tokenSources == nil {
				accounts[i].Credential = true
			} else if registered {
				if source, ok := s.tokenSources.Get(tokenauth.Key{Platform: accounts[i].Kind, Host: accounts[i].Host}); ok {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					_, candidate, tokenErr := source.Resolve(ctx)
					cancel()
					accounts[i].Credential = tokenErr == nil && candidate.Kind != tokenauth.SourceKindGitHubApp
					accounts[i].Ready = accounts[i].Kind == "github" && source.Descriptor().HasActiveGitHubApp()
				}
			}
			if registered && accounts[i].Kind == "github" && s.tokenSources != nil {
				for _, key := range s.tokenSources.Keys() {
					if key.Platform == accounts[i].Kind && key.Host == accounts[i].Host {
						if source, ok := s.tokenSources.Get(key); ok && source.Descriptor().HasActiveGitHubApp() {
							accounts[i].Ready = true
							break
						}
					}
				}
			}
			accounts[i].Ready = accounts[i].Ready || accounts[i].Credential
			if registered && !accounts[i].Ready {
				accounts[i].Reason = "no credential is available"
			}
			if outage, ok := s.syncer.ProviderHostOutage(platform.Kind(accounts[i].Kind), accounts[i].Host); ok {
				accounts[i].Reason = outage.Reason
			}

		}
	}

	slices.SortFunc(accounts, func(a, b accountsapi.Account) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Host, b.Host)
	})
	return accounts, dataDir
}
