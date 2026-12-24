package command

import (
	"bytes"
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// RecordUnguarded counts a transaction that already happened without a decision, past any ceiling, in the period it
// happened in. The key makes a repeat count nothing. in.Request.Unguarded says when and why.
func (c *Commands) RecordUnguarded(ctx context.Context, in DecideInput) (DecideOutput, error) {
	if err := policyapi.CheckContextOwner(in.Request.Context, in.Service); err != nil {
		return DecideOutput{}, err
	}
	hash, err := in.Request.Hash()
	if err != nil {
		return DecideOutput{}, err
	}
	var (
		out      DecideOutput
		overruns []float64
	)
	err = c.store.RunInTx(ctx, func(ctx context.Context) error {
		opening, openErr := c.store.Open(ctx, in.Key, in.Request.Context)
		if openErr != nil {
			return openErr
		}
		if existing := opening.Existing; existing != nil {
			if !bytes.Equal(existing.RequestHash, hash) {
				return errs.New(errs.IdempotencyKeyReused, "")
			}
			out = DecideOutput{Decision: *existing, Replayed: true}
			return nil
		}
		now := c.readNow()
		if ageErr := in.Request.Unguarded.CheckAge(now); ageErr != nil {
			return ageErr
		}
		id, idErr := c.ids.NewV7()
		if idErr != nil {
			return idErr
		}
		decision := domain.NewDecision(id, in.Key, hash, in.Request, now)
		overruns, openErr = c.saveUnguarded(ctx, &decision, in.Request, opening.InForce, now)
		out = DecideOutput{Decision: decision}
		return openErr
	})
	if err != nil {
		return DecideOutput{}, err
	}
	if !out.Replayed {
		c.metrics.recordConfirmed(ctx, out.Decision, overruns)
	}
	return out, nil
}

func (c *Commands) saveUnguarded(ctx context.Context, decision *domain.Decision, request domain.Request, inForce policyapi.InForce, now time.Time) ([]float64, error) {
	assessment, err := c.assess(ctx, request, inForce, now)
	if err != nil {
		return nil, err
	}
	hold := domain.Hold{Reservations: domain.ToReservations(assessment.Charges), Bound: domain.BoundNone, Used: true}
	decision.RecordUnguarded(inForce, assessment, now)
	results, err := c.store.CreateDecision(ctx, *decision, request.Keep(inForce), hold)
	if err != nil {
		return nil, err
	}
	accepted, exceeded, err := readResults(hold, results)
	if err != nil {
		return nil, err
	}
	if len(exceeded) > 0 {
		addExceeded(&assessment, exceeded)
		decision.RecordUnguarded(inForce, assessment, now)
		if err = c.store.ReviseAttempt(ctx, *decision, accepted); err != nil {
			return nil, err
		}
	}
	totals := make([]int64, len(results))
	for i, result := range results {
		totals[i] = result.Total
	}
	return measureOverruns(hold.Reservations, totals), nil
}
