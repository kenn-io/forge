package server

import (
	"context"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/internal/server/accountsapi"
	"go.kenn.io/forge/internal/server/configreload"
	"go.kenn.io/forge/internal/tokenauth"
	"go.kenn.io/forge/platform"
)

func (s *Server) providerAccounts(kind, host string) ([]accountsapi.Account, string) {
	s.cfgMu.Lock()
	if s.cfg == nil {
		s.cfgMu.Unlock()
		return []accountsapi.Account{}, ""
	}
	dataDir := s.cfg.DataDir
	hosts := configreload.SnapshotStartupConfig(s.cfg).ProviderHosts
	s.cfgMu.Unlock()
	if s.syncer != nil {
		for _, provider := range s.syncer.Registry().Providers() {
			key := tokenauth.Key{Platform: string(provider.Platform()), Host: provider.Host()}
			if !slices.Contains(hosts, key) {
				hosts = append(hosts, key)
			}
		}
	}
	accounts := make([]accountsapi.Account, 0, len(hosts))
	for _, key := range hosts {
		if s.syncer != nil && s.syncer.UnusedDefaultProvider(platform.Kind(key.Platform)) {
			continue
		}
		if kind == "" || key.Platform == kind && strings.EqualFold(key.Host, host) {
			accounts = append(accounts, s.providerAccount(key))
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

func (s *Server) providerAccount(key tokenauth.Key) accountsapi.Account {
	account := accountsapi.Account{Kind: key.Platform, Host: key.Host}
	if s.syncer != nil {
		if _, err := s.syncer.Registry().Provider(platform.Kind(key.Platform), key.Host); err == nil {
			account.Credential = s.hasPersonalCredential(key)
			account.Ready = account.Credential || s.hasGitHubReadiness(key)
			if !account.Ready {
				account.Reason = "no credential is available"
			}
		}
		if outage, ok := s.syncer.ProviderHostOutage(platform.Kind(key.Platform), key.Host); ok {
			account.Reason = outage.Reason
		}
	}
	return account
}

func (s *Server) hasPersonalCredential(key tokenauth.Key) bool {
	if s.tokenSources == nil {
		return true
	}
	source, ok := s.tokenSources.Get(key)
	if !ok || source == nil {
		return false
	}
	// Mutation auth skips GitHub App tokens.
	ctx, cancel := context.WithTimeout(tokenauth.WithMutationAuth(context.Background()), 3*time.Second)
	defer cancel()
	_, err := source.Token(ctx)
	return err == nil
}

func (s *Server) hasGitHubReadiness(host tokenauth.Key) bool {
	if host.Platform != string(platform.KindGitHub) {
		return false
	}
	return slices.ContainsFunc(s.tokenSources.Keys(), func(key tokenauth.Key) bool {
		if key.Platform != host.Platform || key.Host != host.Host {
			return false
		}
		source, ok := s.tokenSources.Get(key)
		return ok && (source.Descriptor().HasActiveGitHubApp() || strings.HasPrefix(key.Scope, "owner:") && s.hasPersonalCredential(key))
	})
}
