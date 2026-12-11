package operationapi

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func newWriteCredCacheHandlers() *Handlers {
	now := func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	return &Handlers{
		Now:                    &now,
		WriteCredProbeInFlight: new(map[string]chan struct{}),
		WriteCredProbeMu:       new(sync.Mutex),
		WriteCredProbeGen:      new(uint64),
		WriteCredProbes:        new(map[string]WriteCredentialProbe),
	}
}

var missingGate = WriteCredentialGate{Code: AvailabilityCodeMissingWriteCredential, Reason: "missing"}

func TestCachedWriteCredentialGateDropsVerdictFromProbeStartedBeforeInvalidation(t *testing.T) {
	h := newWriteCredCacheHandlers()
	started := make(chan struct{})
	release := make(chan struct{})
	first := make(chan WriteCredentialGate)
	go func() {
		first <- h.CachedWriteCredentialGate("k", func() WriteCredentialGate {
			close(started)
			<-release
			return missingGate
		})
	}()
	<-started
	h.InvalidateWriteCredentialProbes()
	close(release)
	assert.Equal(t, missingGate, <-first)

	probes := 0
	got := h.CachedWriteCredentialGate("k", func() WriteCredentialGate {
		probes++
		return WriteCredentialGate{}
	})
	assert.Equal(t, WriteCredentialGate{}, got)
	assert.Equal(t, 1, probes)
}
