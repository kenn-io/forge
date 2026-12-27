package semantic

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"go.kenn.io/kit/embedclient"
	"go.kenn.io/kit/vector"
)

// minRefreshGap keeps frequent syncs from rereading every description and
// comment more than once a minute.
const minRefreshGap = time.Minute

// Wake asks Run to start a pass now. It never blocks.
func (x *Indexer) Wake() {
	select {
	case x.wake <- struct{}{}:
	default:
	}
}

// Run refreshes the index until ctx ends. A failed pass is retried on the
// next tick or wake; the endpoint client already retries transient errors
// within a pass.
func (x *Indexer) Run(ctx context.Context) {
	x.runMu.Lock()
	if x.stopped {
		x.runMu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(ctx)
	x.cancel = cancel
	x.runMu.Unlock()
	defer cancel()
	schedulePasses(ctx, x.interval, x.wake, func() {
		if err := x.Refresh(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("semantic index refresh failed", "err", err)
		}
	})
}

// Stop cancels the index pass and any model download when search is turned off.
func (x *Indexer) Stop() {
	x.runMu.Lock()
	defer x.runMu.Unlock()
	x.stopped = true
	if x.cancel != nil {
		x.cancel()
	}
}

// schedulePasses runs pass now, then after every tick or wake until ctx
// ends. Passes start at least minRefreshGap apart: a trigger that arrives
// sooner waits out the gap, and the next pass answers every wake that
// arrived before it started.
func schedulePasses(ctx context.Context, interval time.Duration, wake chan struct{}, pass func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-wake:
		default:
		}
		started := time.Now()
		pass()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-wake:
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(started.Add(minRefreshGap))):
		}
	}
}

// Refresh runs one pass: mirror the Forge database, then embed what is
// pending.
func (x *Indexer) Refresh(ctx context.Context) error {
	if err := x.syncMirror(ctx); err != nil {
		return err
	}
	// A full index has no batches to trigger discovery after a disk cleanup.
	var repairErr error
	if resolve := x.encoder.resolve; resolve != nil {
		previous := x.ModelError()
		if _, _, err := resolve(ctx, nil); err != nil || previous != nil {
			_, _, repairErr = resolve(ctx, func(ctx context.Context, _ int64) (bool, error) {
				// A running server may still serve searches during a bundle upgrade.
				if _, _, lookupErr := resolve(ctx, nil); lookupErr != nil && ctx.Err() == nil {
					x.encoder.recordModel(ErrModelDownloading)
				}
				return true, nil
			})
			if ctx.Err() != nil {
				x.encoder.recordModel(previous)
				return ctx.Err()
			}
			x.encoder.recordModel(repairErr)
		}
	}
	_, err := vector.Fill(ctx, x.store, x.encoder.key, x.encoder.documents,
		vector.WithFillSplit[string](splitOptions),
		vector.WithFillBatch[string](x.encoder.fillBatchOptions()...),
		vector.WithFillBatchErrorIsolation[string](inputRejected),
		vector.WithFillEncodeError[string](func(doc string, err error) bool {
			if inputRejected(err) {
				slog.Debug("semantic index skipped a document the endpoint rejected", "doc", doc, "err", err)
				return true
			}
			return false
		}),
	)
	if err != nil {
		return errors.Join(repairErr, fmt.Errorf("semantic: fill: %w", err))
	}
	return repairErr
}

// inputRejected reports an endpoint refusal of the input itself, such as
// text over the model's limit. Only those documents are skipped; every other
// failure aborts the pass so a misconfigured or unreachable endpoint never
// stamps the corpus as skipped.
func inputRejected(err error) bool {
	apiErr, ok := errors.AsType[*embedclient.APIError](err)
	return ok && apiErr.InputRejected()
}
