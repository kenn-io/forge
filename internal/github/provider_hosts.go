package github

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"go.kenn.io/forge/platform"
)

// providerHostState is the per-host provider wiring that sync, rate-limit
// reporting, and operation availability read. A published state is never
// changed: setters and AddProviderHost publish a modified copy, so readers on
// other goroutines keep a consistent view without locking.
type providerHostState struct {
	rateTrackers         map[string]*RateTracker // provider/host bucket -> tracker
	writeRateTrackers    map[string]*RateTracker // provider/host bucket -> mutation-credential REST tracker
	writeGQLRateTrackers map[string]*RateTracker // provider/host bucket -> mutation-credential GraphQL tracker
	budgets              map[string]*SyncBudget  // provider/host bucket -> budget
	fetchers             map[string]*GraphQLFetcher
	routers              map[string]*HostRouter
	ratePrincipalLabels  map[string]string
	outages              map[ProviderHostKey]ProviderHostOutage
}

// ProviderHostKey canonically identifies a provider kind and host for outage
// and startup-discovery tracking.
type ProviderHostKey struct {
	platform platform.Kind
	host     string
}

// NewProviderHostKey normalizes kind and host into a comparable ProviderHostKey.
func NewProviderHostKey(kind platform.Kind, host string) ProviderHostKey {
	if kind == "" {
		kind = platform.KindGitHub
	}
	return ProviderHostKey{platform: kind, host: canonicalRepoHost(strings.TrimSpace(host))}
}

// ProviderHostOutage describes a configured provider host that is not
// registered because it failed to start.
type ProviderHostOutage struct {
	// Reason is safe to show to users: it never carries provider response
	// text, account identifiers, or credentials.
	Reason string
	// RetryAt is when the next start attempt runs. It is zero when the
	// failure cannot clear on its own and no attempt is scheduled.
	RetryAt time.Time
	// Starting reports that the host's initial background startup probe has
	// not settled yet. Scheduled sync passes skip repositories on starting
	// hosts without recording sync errors.
	Starting bool
}

var emptyProviderHostState = &providerHostState{}

func (s *Syncer) hosts() *providerHostState {
	if state := s.hostState.Load(); state != nil {
		return state
	}
	return emptyProviderHostState
}

// updateHosts publishes a copy of the current host state changed by update.
// Writers serialize on hostStateMu; readers never block.
func (s *Syncer) updateHosts(update func(*providerHostState)) {
	s.hostStateMu.Lock()
	defer s.hostStateMu.Unlock()
	next := *s.hosts()
	update(&next)
	s.hostState.Store(&next)
}

// ProviderHostWiring is the provider state a host contributes once it starts.
type ProviderHostWiring struct {
	Providers            []platform.Provider
	RateTrackers         map[string]*RateTracker
	WriteRateTrackers    map[string]*RateTracker
	WriteGQLRateTrackers map[string]*RateTracker
	Budgets              map[string]*SyncBudget
	Fetchers             map[string]*GraphQLFetcher
	Routers              map[string]*HostRouter
	RatePrincipalLabels  map[string]string
}

// AddProviderHost registers a provider host that failed to start with the
// rest and has since recovered. A host with a recorded outage stays marked as
// starting until OnStartupHostReady stages its saved sync state, so callers
// follow it with OnStartupHostReady or ClearProviderHostOutage. Entries that
// already exist are an error: a host is added at most once.
func (s *Syncer) AddProviderHost(kind platform.Kind, host string, wiring ProviderHostWiring) error {
	changed, err := s.addProviderHostLocked(kind, host, wiring)
	if err != nil {
		return err
	}
	if changed {
		s.notifyProviderHostOutageChanged()
	}
	return nil
}

func (s *Syncer) addProviderHostLocked(kind platform.Kind, host string, wiring ProviderHostWiring) (bool, error) {
	s.hostStateMu.Lock()
	defer s.hostStateMu.Unlock()
	current := s.hosts()
	for name, shared := range map[string]string{
		"rate tracker":               sharedKey(current.rateTrackers, wiring.RateTrackers),
		"write rate tracker":         sharedKey(current.writeRateTrackers, wiring.WriteRateTrackers),
		"write GraphQL rate tracker": sharedKey(current.writeGQLRateTrackers, wiring.WriteGQLRateTrackers),
		"sync budget":                sharedKey(current.budgets, wiring.Budgets),
		"GraphQL fetcher":            sharedKey(current.fetchers, wiring.Fetchers),
		"credential router":          sharedKey(current.routers, wiring.Routers),
	} {
		if shared != "" {
			return false, fmt.Errorf("add provider host %s/%s: %s %q already exists", kind, host, name, shared)
		}
	}
	for _, provider := range wiring.Providers {
		if err := s.directClients.Register(provider); err != nil {
			return false, fmt.Errorf("add provider host %s/%s: %w", kind, host, err)
		}
	}
	for _, budget := range wiring.Budgets {
		if budget != nil {
			budget.setPaceLead(s.interval)
		}
	}
	// Hosts usually register after SetArchiveService ran, so install the same
	// reset hook it installs on hosts present at that point.
	for key, rt := range wiring.RateTrackers {
		if rt != nil {
			rt.SetOnWindowReset(s.windowResetHook(wiring.Budgets[key]))
		}
	}
	next := *current
	next.rateTrackers = mergedMap(current.rateTrackers, wiring.RateTrackers)
	next.writeRateTrackers = mergedMap(current.writeRateTrackers, wiring.WriteRateTrackers)
	next.writeGQLRateTrackers = mergedMap(current.writeGQLRateTrackers, wiring.WriteGQLRateTrackers)
	next.budgets = mergedMap(current.budgets, wiring.Budgets)
	next.fetchers = mergedMap(current.fetchers, wiring.Fetchers)
	next.routers = mergedMap(current.routers, wiring.Routers)
	next.ratePrincipalLabels = mergedMap(current.ratePrincipalLabels, wiring.RatePrincipalLabels)
	next.outages = maps.Clone(current.outages)
	key := NewProviderHostKey(kind, host)
	changed := false
	if existing, ok := current.outages[key]; ok && !existing.Starting {
		// A host with a recorded outage has not registered during this run,
		// so its saved completion times and list ETags are not staged yet.
		// A retry that succeeds after a failed first attempt keeps the host
		// gated like a first start until OnStartupHostReady stages them.
		next.outages[key] = ProviderHostOutage{Reason: "starting up", Starting: true}
		changed = true
	}
	s.hostState.Store(&next)
	return changed, nil
}

// SetProviderHostOutage records why a configured provider host is not
// registered and when it is next retried.
func (s *Syncer) SetProviderHostOutage(kind platform.Kind, host string, outage ProviderHostOutage) {
	changed := false
	s.updateHosts(func(state *providerHostState) {
		key := NewProviderHostKey(kind, host)
		if prev, exists := state.outages[key]; exists && prev == outage {
			return
		}
		state.outages = maps.Clone(state.outages)
		if state.outages == nil {
			state.outages = make(map[ProviderHostKey]ProviderHostOutage)
		}
		state.outages[key] = outage
		changed = true
	})
	if changed {
		s.notifyProviderHostOutageChanged()
	}
}

// ClearProviderHostOutage removes any recorded startup outage for a configured
// provider host without registering a provider client.
func (s *Syncer) ClearProviderHostOutage(kind platform.Kind, host string) {
	if s.clearProviderHostOutage(kind, host) {
		s.notifyProviderHostOutageChanged()
	}
}

func (s *Syncer) clearProviderHostOutage(kind platform.Kind, host string) bool {
	cleared := false
	s.updateHosts(func(state *providerHostState) {
		if len(state.outages) == 0 {
			return
		}
		key := NewProviderHostKey(kind, host)
		if _, ok := state.outages[key]; !ok {
			return
		}
		state.outages = maps.Clone(state.outages)
		delete(state.outages, key)
		cleared = true
	})
	return cleared
}

func (s *Syncer) notifyProviderHostOutageChanged() {
	if fn := s.onProviderHostOutageChanged.Load(); fn != nil && *fn != nil {
		(*fn)()
	}
}

// ProviderHostOutage reports why a configured provider host is unavailable.
// It reports false for registered hosts and hosts that were never configured.
func (s *Syncer) ProviderHostOutage(kind platform.Kind, host string) (ProviderHostOutage, bool) {
	if s == nil {
		return ProviderHostOutage{}, false
	}
	outage, ok := s.hosts().outages[NewProviderHostKey(kind, host)]
	return outage, ok
}

// IsProviderHostStarting reports whether a configured provider host is still
// running its initial background startup probe.
func (s *Syncer) IsProviderHostStarting(kind platform.Kind, host string) bool {
	outage, ok := s.ProviderHostOutage(kind, host)
	return ok && outage.Starting
}

// StartingProviderHosts returns the sorted unique hostnames of configured
// provider hosts still running initial background startup or staging sync state.
func (s *Syncer) StartingProviderHosts() []string {
	if s == nil {
		return nil
	}
	seen := make(map[string]struct{})
	for key, outage := range s.hosts().outages {
		if outage.Starting {
			seen[key.host] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

func mergedMap[V any](current, added map[string]V) map[string]V {
	if len(added) == 0 {
		return current
	}
	merged := make(map[string]V, len(current)+len(added))
	maps.Copy(merged, current)
	maps.Copy(merged, added)
	return merged
}

// sharedKey returns a key present in both maps, or "" when none is.
func sharedKey[V any](current, added map[string]V) string {
	for key := range added {
		if _, ok := current[key]; ok {
			return key
		}
	}
	return ""
}
