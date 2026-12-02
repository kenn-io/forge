package server

import (
	"slices"
	"strings"

	"go.kenn.io/forge/internal/server/accountsapi"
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
			accounts[i].Ready = err == nil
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
