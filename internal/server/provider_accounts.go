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
		if platform.IsTangled(key.Platform) {
			continue // read anonymously, so there is no account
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
			var rejected bool
			account.Credential, rejected = s.personalCredential(key)
			account.Ready = account.Credential && !rejected
			if !account.Credential && key.Platform == string(platform.KindGitHub) {
				account.Ready, rejected = s.gitHubFallbackReadiness(key)
			}
			if rejected {
				account.Reason = "Token rejected"
			} else if !account.Ready {
				account.Reason = "no credential is available"
			}
		}
		if outage, ok := s.syncer.ProviderHostOutage(platform.Kind(key.Platform), key.Host); ok {
			account.Reason = outage.Reason
		}
	}
	return account
}

// personalCredential reports whether key has a token, and whether the provider
// refused that token on its latest read.
func (s *Server) personalCredential(key tokenauth.Key) (found, rejected bool) {
	if s.tokenSources == nil {
		return true, false
	}
	source, ok := s.tokenSources.Get(key)
	if !ok || source == nil {
		return false, false
	}
	// Mutation auth skips GitHub App tokens.
	ctx, cancel := context.WithTimeout(tokenauth.WithMutationAuth(context.Background()), 3*time.Second)
	defer cancel()
	token, err := source.Token(ctx)
	if err == nil && platform.TokenRejected(token) {
		// Sync may use another source, so this one can still cache the CLI's old token.
		source.Invalidate(token)
		token, err = source.Token(ctx)
	}
	return err == nil, err == nil && platform.TokenRejected(token)
}

func (s *Server) gitHubFallbackReadiness(host tokenauth.Key) (ready, rejected bool) {
	for _, key := range s.tokenSources.Keys() {
		if key.Platform != host.Platform || key.Host != host.Host {
			continue
		}
		source, ok := s.tokenSources.Get(key)
		if !ok || source == nil {
			continue
		}
		if source.Descriptor().HasActiveGitHubApp() {
			return true, false
		}
		if !strings.HasPrefix(key.Scope, "owner:") {
			continue
		}
		found, refused := s.personalCredential(key)
		if found && !refused {
			return true, false
		}
		rejected = rejected || refused
	}
	return false, rejected
}
