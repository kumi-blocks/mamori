package command

import (
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
)

type ConfirmInput struct {
	ID       ids.UUID
	ClientID string
	Attempt  int64
	// Amount is the real amount, or nil when it is the decided one.
	Amount *int64
}

// Confirm moves what the decision reserved to what was used, in the period it was decided in.
func (c *Commands) Confirm(ctx context.Context, in ConfirmInput) (domain.Decision, error) {
	var (
		decision domain.Decision
		overruns []float64
		changed  bool
	)
	err := c.store.RunInTx(ctx, func(ctx context.Context) error {
		locked, reservations, err := c.store.LockDecision(ctx, in.ID, in.ClientID)
		if err != nil {
			return err
		}
		settlement, err := locked.Confirm(in.Attempt, in.Amount, c.readNow())
		if err != nil {
			return err
		}
		decision, overruns, changed = locked, nil, settlement != domain.SettleNothing
		if !changed {
			return nil
		}
		held := settlement == domain.SettleReserved
		totals, err := c.store.Confirm(ctx, locked.Context, reservations, *locked.ConfirmedAmount, held)
		if err != nil {
			return err
		}
		overruns = measureOverruns(reservations, totals)
		return c.store.SaveSettled(ctx, locked)
	})
	if err != nil {
		return domain.Decision{}, err
	}
	if changed {
		c.metrics.recordConfirmed(ctx, decision, overruns)
	}
	return decision, nil
}

// measureOverruns is how far over its ceiling each counter went: 0.1 is 10% over. A ceiling of 0 has no proportion.
func measureOverruns(reservations []domain.Reservation, totals []int64) []float64 {
	var out []float64
	for i, r := range reservations {
		if r.Ceiling > 0 && totals[i] > r.Ceiling {
			out = append(out, float64(totals[i]-r.Ceiling)/float64(r.Ceiling))
		}
	}
	return out
}

type ReleaseInput struct {
	ID       ids.UUID
	ClientID string
	Attempt  int64
}

// Release returns what the decision reserved.
func (c *Commands) Release(ctx context.Context, in ReleaseInput) (domain.Decision, error) {
	var decision domain.Decision
	err := c.store.RunInTx(ctx, func(ctx context.Context) error {
		locked, reservations, err := c.store.LockDecision(ctx, in.ID, in.ClientID)
		if err != nil {
			return err
		}
		settlement, err := locked.Release(in.Attempt, c.readNow())
		if err != nil {
			return err
		}
		decision = locked
		return c.giveBack(ctx, locked, reservations, settlement)
	})
	if err != nil {
		return domain.Decision{}, err
	}
	return decision, nil
}

func (c *Commands) expire(ctx context.Context, decision domain.Decision, reservations []domain.Reservation, now time.Time) error {
	settlement := decision.Expire(now)
	return c.giveBack(ctx, decision, reservations, settlement)
}

func (c *Commands) giveBack(ctx context.Context, decision domain.Decision, reservations []domain.Reservation, settlement domain.Settlement) error {
	if settlement == domain.SettleNothing {
		return nil
	}
	if err := c.store.ReturnReserved(ctx, decision.Context, reservations); err != nil {
		return err
	}
	return c.store.SaveSettled(ctx, decision)
}
