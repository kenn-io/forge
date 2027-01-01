package github

import (
	"context"

	platformgithub "go.kenn.io/forge/platform/github"
)

// maxOverlappingRefreshes bounds the refreshes that overlap their reads. One
// pull request sends up to 12 at once, and GitHub refuses an account's requests
// past 100 in flight, counting its other tools and Forge servers.
const maxOverlappingRefreshes = 3

// readTogether is ReadTogether within maxOverlappingRefreshes. A refresh past
// that limit reads in turn, which is slower but never waits for another.
func (s *Syncer) readTogether(ctx context.Context, reads ...func(context.Context)) {
	if !platformgithub.SequentialReads(ctx) && !platformgithub.OverlappingReads(ctx) {
		select {
		case s.overlapSlots <- struct{}{}:
			defer func() { <-s.overlapSlots }()
		default:
			ctx = platformgithub.WithSequentialReads(ctx)
		}
	}
	platformgithub.ReadTogether(ctx, reads...)
}
