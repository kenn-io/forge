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
			accounts[i].Ready = err == nil
			if accounts[i].Ready && s.tokenSources != nil {
				labels := map[string]bool{}
				for _, sourceKey := range s.tokenSources.Keys() {
					if sourceKey.Platform != accounts[i].Kind || sourceKey.Host != accounts[i].Host {
						continue
					}
					source, ok := s.tokenSources.Get(sourceKey)
					if !ok {
						continue
					}
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					_, candidate, err := source.Resolve(ctx)
					cancel()
					if err != nil {
						continue
					}
					switch candidate.Kind {
					case tokenauth.SourceKindEnv, tokenauth.SourceKindBitbucketEnv:
						labels["Environment variable"] = true
					case tokenauth.SourceKindFile:
						labels["Token file"] = true
					case tokenauth.SourceKindGitHubCLI:
						labels["gh"] = true
					case tokenauth.SourceKindGitLabCLI:
						labels["glab"] = true
					case tokenauth.SourceKindForgejoCLI:
						labels["fj"] = true
					case tokenauth.SourceKindGitHubApp:
						labels["GitHub App"] = true
					}
				}
				parts := make([]string, 0, len(labels))
				for label := range labels {
					parts = append(parts, label)
				}
				slices.Sort(parts)
				accounts[i].Source = strings.Join(parts, ", ")
				accounts[i].Ready = len(parts) > 0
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
