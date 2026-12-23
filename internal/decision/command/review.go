package command

import (
	"context"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

type ReviewInput struct {
	ID         ids.UUID
	Attempt    int64
	Resolution domain.Resolution
	Reason     string
	ReviewedBy string
}

// Review records what a person answered. An approval takes the limits the attempt left alone, in the period it was
// decided in, and the caller then goes on as after any allow.
func (c *Commands) Review(ctx context.Context, in ReviewInput) (domain.Reviewed, error) {
	var out domain.Reviewed
	err := c.store.RunInTx(ctx, func(ctx context.Context) error {
		var err error
		if out, err = c.store.LockReviewed(ctx, in.ID); err != nil {
			return err
		}
		changed, err := out.Resolve(in.Attempt, domain.Review{
			Resolution: in.Resolution, Reason: in.Reason, ReviewedBy: in.ReviewedBy, ReviewedAt: c.readNow(),
		})
		if err != nil || !changed {
			return err
		}
		hold, err := c.readApprovedHold(ctx, out)
		if err != nil {
			return err
		}
		results, err := c.store.SaveReviewed(ctx, out, hold)
		if err != nil {
			return err
		}
		if err = checkApproved(hold, results); err != nil {
			return err
		}
		return c.store.RecordReview(ctx, out.Decision, out.Review)
	})
	return out, err
}

// readApprovedHold evaluates again the version and the moment of the attempt, which give the charges it had.
func (c *Commands) readApprovedHold(ctx context.Context, reviewed domain.Reviewed) (domain.Hold, error) {
	decision := reviewed.Decision
	if decision.Outcome != policyapi.EffectAllow {
		return domain.Hold{}, nil
	}
	compiled, err := c.store.LoadPolicy(ctx, policyapi.InForce{Mode: decision.Mode, PolicyID: decision.PolicyID, Version: decision.PolicyVersion})
	if err != nil {
		return domain.Hold{}, err
	}
	charges := compiled.Evaluate(reviewed.Request.ToInput(decision.DecidedAt)).Charges
	return domain.Hold{Reservations: domain.ToReservations(charges), Bound: domain.BoundDenials}, nil
}

// checkApproved undoes the approval when a counter did not take its part: the review stays open.
func checkApproved(hold domain.Hold, results []domain.Reserved) error {
	for i, result := range results {
		if result.Accepted {
			continue
		}
		if hold.Reservations[i].OnExceed == policyapi.EffectDeny {
			return errs.New(errcodes.LimitDenies, "other transactions used the limit while this one waited")
		}
		return errs.New(errcodes.AmountOverflow, "the total of a limit does not fit in a 64-bit integer")
	}
	return nil
}
