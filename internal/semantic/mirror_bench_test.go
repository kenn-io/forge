package semantic

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"go.kenn.io/forge/internal/db"
)

// BenchmarkRemoveUnseen removes 500 of 2,000 documents, as when a repository
// goes inactive. The time is mostly disk commits, so point TMPDIR at a real
// disk; a tmpfs hides the cost.
func BenchmarkRemoveUnseen(b *testing.B) {
	const total, stale = 2000, 500
	sources := make([]db.SemanticSource, total)
	seen := make(map[string]struct{}, total-stale)
	for i := range sources {
		id := int64(i + 1)
		sources[i] = pull(id, 1, i+1, fmt.Sprintf("Change %d", id), strings.Repeat("cache text ", 30))
		if i >= stale {
			seen[docKey(db.SemanticSourcePull, id)] = struct{}{}
		}
	}
	f := newFixture(b)
	f.sources.set(sources...)
	x := f.open(b, "test-model")
	for b.Loop() {
		b.StopTimer()
		// Puts back the documents the previous iteration removed.
		require.NoError(b, x.Refresh(b.Context()))
		b.StartTimer()
		require.NoError(b, x.removeUnseen(b.Context(), seen))
	}
}
