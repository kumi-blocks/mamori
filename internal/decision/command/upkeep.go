package command

import (
	"context"
	"fmt"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
)

const (
	cleanupBatch = 1000
	// maxCleanupBatches bounds one run, so a long backlog does not hold the loop of its tenant.
	maxCleanupBatches = 50
	// periodLife is longer than the longest period, a month, with a night window and any timezone.
	periodLife = 40 * 24 * time.Hour
	// counterLife keeps the total of a period while a transaction of it may still be reported. A later confirm creates
	// the counter again.
	counterLife = domain.MaxUnguardedAge + periodLife
)

type ExpireOutput struct {
	Expired int
	Failed  map[ids.UUID]error
	// Overdue is how long the oldest decision still open past its deadline has waited; zero when none is left.
	Overdue time.Duration
}

// ExpireLapsed ends up to limit decisions of the tenant in ctx whose deadline passed, one transaction each. One locked
// by a confirm or release in flight is left for the next run.
func (c *Commands) ExpireLapsed(ctx context.Context, limit int) (ExpireOutput, error) {
	out := ExpireOutput{Failed: map[ids.UUID]error{}}
	now := c.readNow()
	var skip []ids.UUID
	for out.Expired < limit {
		id, found, err := c.expireNext(ctx, now, skip)
		if err != nil && id.IsNil() {
			return out, err
		}
		if !found {
			break
		}
		if err != nil {
			out.Failed[id] = err
			skip = append(skip, id)
			continue
		}
		out.Expired++
	}
	err := c.store.RunInTx(ctx, func(ctx context.Context) error {
		oldest, readErr := c.store.ReadOldestLapsed(ctx, now)
		if readErr != nil {
			return fmt.Errorf("measure overdue decisions: %w", readErr)
		}
		out.Overdue = 0
		if oldest != nil {
			out.Overdue = now.Sub(*oldest)
		}
		return nil
	})
	return out, err
}

// expireNext answers the id of the decision it found even when it could not expire it.
func (c *Commands) expireNext(ctx context.Context, now time.Time, skip []ids.UUID) (ids.UUID, bool, error) {
	var (
		id    ids.UUID
		found bool
	)
	err := c.store.RunInTx(ctx, func(ctx context.Context) error {
		id, found = ids.Nil, false
		decision, reservations, ok, err := c.store.LockNextLapsed(ctx, now, skip)
		if err != nil || !ok {
			return err
		}
		id, found = decision.ID, true
		return c.expire(ctx, decision, reservations, now)
	})
	return id, found, err
}

type CleanupOutput struct {
	Requests int64
	Counters int64
}

// Cleanup deletes the requests older than retention, with their reservations, and the counters of periods that are over.
func (c *Commands) Cleanup(ctx context.Context, retention time.Duration) (CleanupOutput, error) {
	now := c.readNow()
	requests, err := c.deleteBatches(ctx, now.Add(-retention), c.store.DeleteRequests)
	if err != nil {
		return CleanupOutput{Requests: requests}, fmt.Errorf("delete old requests: %w", err)
	}
	counters, err := c.deleteBatches(ctx, now.Add(-counterLife), c.store.DeleteCounters)
	if err != nil {
		return CleanupOutput{Requests: requests, Counters: counters}, fmt.Errorf("delete dead counters: %w", err)
	}
	return CleanupOutput{Requests: requests, Counters: counters}, nil
}

type deleteFunc func(ctx context.Context, before time.Time, limit int) (int64, error)

func (c *Commands) deleteBatches(ctx context.Context, before time.Time, del deleteFunc) (int64, error) {
	var total int64
	for range maxCleanupBatches {
		var deleted int64
		err := c.store.RunInTx(ctx, func(ctx context.Context) error {
			var err error
			deleted, err = del(ctx, before, cleanupBatch)
			return err
		})
		if err != nil {
			return total, err
		}
		total += deleted
		if deleted < cleanupBatch {
			break
		}
	}
	return total, nil
}
