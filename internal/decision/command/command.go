package command

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/clock"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// maxOpenings is how many times Decide starts over after it expired the lapsed attempt it found.
const maxOpenings = 3

var errStillLapsed = errors.New("decision: the attempt lapsed again while it was decided")

type Commands struct {
	store   domain.Store
	clock   clock.Clock
	ids     *ids.Generator
	metrics *Metrics
}

func New(store domain.Store, c clock.Clock, metrics *Metrics) *Commands {
	return &Commands{store: store, clock: c, ids: ids.NewGenerator(c), metrics: metrics}
}

// readNow has the precision Postgres keeps, so an answer and its replay show the same moment.
func (c *Commands) readNow() time.Time {
	return c.clock.Now().UTC().Truncate(time.Microsecond)
}

type DecideInput struct {
	Key     domain.Key
	Request domain.Request
	// Service is the service of Kumi that asks, empty for an app of the tenant.
	Service string
}

type DecideOutput struct {
	Decision domain.Decision
	Replayed bool
	// OtherRequest is true when the decision answers a request that came before with the same key, and not this one.
	OtherRequest bool

	lapsed bool
}

// Decide answers a request and reserves its limits. The same key with the same request gets the answer it already has,
// or a new attempt when that answer holds nothing anymore. Another request with the key is refused to an app. For a
// service it takes the place of a reserved attempt, because a fee may change between two tries of one transaction.
func (c *Commands) Decide(ctx context.Context, in DecideInput) (DecideOutput, error) {
	if err := policyapi.CheckContextOwner(in.Request.Context, in.Service); err != nil {
		return DecideOutput{}, err
	}
	hash, err := in.Request.Hash()
	if err != nil {
		return DecideOutput{}, err
	}
	for range maxOpenings {
		var out DecideOutput
		err = c.store.RunInTx(ctx, func(ctx context.Context) error {
			var txErr error
			out, txErr = c.decideInTx(ctx, in, hash)
			return txErr
		})
		if err != nil || !out.lapsed {
			return out, err
		}
	}
	return DecideOutput{}, errStillLapsed
}

func (c *Commands) decideInTx(ctx context.Context, in DecideInput, hash []byte) (DecideOutput, error) {
	opening, err := c.store.Open(ctx, in.Key, in.Request.Context)
	if err != nil {
		return DecideOutput{}, err
	}
	now := c.readNow()
	if opening.Existing == nil {
		id, idErr := c.ids.NewV7()
		if idErr != nil {
			return DecideOutput{}, idErr
		}
		decision := domain.NewDecision(id, in.Key, hash, in.Request, now)
		return c.evaluate(ctx, decision, in.Request, opening.InForce, now, nil, c.store.CreateDecision)
	}
	existing := *opening.Existing
	other := !bytes.Equal(existing.RequestHash, hash)
	if other && (in.Service == "" || existing.Context != in.Request.Context) {
		return DecideOutput{}, errs.New(errs.IdempotencyKeyReused, "")
	}
	if existing.IsLapsed(now) {
		return DecideOutput{lapsed: true}, c.expireOwn(ctx, existing, now)
	}
	if !isOpenTo(existing, other) {
		return DecideOutput{Decision: existing, Replayed: true, OtherRequest: other}, nil
	}
	locked, held, err := c.store.LockDecision(ctx, existing.ID, in.Key.ClientID)
	if err != nil {
		return DecideOutput{}, err
	}
	if !isOpenTo(locked, other) {
		return DecideOutput{Decision: locked, Replayed: true, OtherRequest: other}, nil
	}
	if !locked.CanGiveWay() {
		held = nil
	}
	locked.Replace(hash, in.Request)
	return c.evaluate(ctx, locked, in.Request, opening.InForce, now, held, c.store.SaveAttempt)
}

func isOpenTo(decision domain.Decision, other bool) bool {
	return decision.CanDecideAgain() || (other && decision.CanGiveWay())
}

// expireOwn ends the lapsed attempt in a transaction of its own: returning its counters and reserving the new ones in
// one would lock counters out of order.
func (c *Commands) expireOwn(ctx context.Context, decision domain.Decision, now time.Time) error {
	locked, reservations, err := c.store.LockDecision(ctx, decision.ID, decision.ClientID)
	if err != nil {
		return err
	}
	return c.expire(ctx, locked, reservations, now)
}

type saveFunc func(ctx context.Context, decision domain.Decision, request domain.Request, hold domain.Hold) ([]domain.Reserved, error)

// evaluate starts an attempt. held is what the attempt it takes the place of still has in the counters.
func (c *Commands) evaluate(ctx context.Context, decision domain.Decision, request domain.Request, inForce policyapi.InForce, now time.Time, held []domain.Reservation, save saveFunc) (DecideOutput, error) {
	assessment, err := c.assess(ctx, request, inForce, now)
	if err != nil {
		return DecideOutput{}, err
	}
	hold := toHold(inForce.Mode, assessment)
	if len(held) > 0 {
		if err = c.store.TakeBack(ctx, request.Context, held, hold.Reservations); err != nil {
			return DecideOutput{}, err
		}
	}
	if assessment.Verdict == policyapi.EffectReview && len(hold.Reservations) == 0 {
		if err = c.checkTotals(ctx, request.Context, &assessment); err != nil {
			return DecideOutput{}, err
		}
	}
	before := decision
	decision.Decide(inForce, assessment, request.ExpiresIn, now)
	results, err := save(ctx, decision, request.Keep(inForce), hold)
	if err != nil {
		return DecideOutput{}, err
	}
	accepted, exceeded, err := readResults(hold, results)
	if err != nil {
		return DecideOutput{}, err
	}
	if len(exceeded) > 0 {
		addExceeded(&assessment, exceeded)
		decision = before
		decision.Decide(inForce, assessment, request.ExpiresIn, now)
		if err = c.store.ReviseAttempt(ctx, decision, accepted); err != nil {
			return DecideOutput{}, err
		}
	}
	if decision.Outcome != policyapi.EffectAllow {
		if err = c.store.RecordOutcome(ctx, decision); err != nil {
			return DecideOutput{}, err
		}
	}
	return DecideOutput{Decision: decision}, nil
}

// toHold is what the attempt tries to take: the limits of an allow, or in advisory mode of any verdict, past the
// ceiling.
func toHold(mode policyapi.Mode, assessment policyapi.Assessment) domain.Hold {
	switch {
	case mode == policyapi.ModeAdvisory:
		return domain.Hold{Reservations: domain.ToReservations(assessment.Charges), Bound: domain.BoundNone}
	case assessment.Verdict == policyapi.EffectAllow:
		return domain.Hold{Reservations: domain.ToReservations(assessment.Charges), Bound: domain.BoundCeiling}
	default:
		return domain.Hold{}
	}
}

// readResults splits what the counters took from the limits it exceeded.
func readResults(hold domain.Hold, results []domain.Reserved) ([]domain.Reservation, map[string]bool, error) {
	accepted := make([]domain.Reservation, 0, len(results))
	exceeded := map[string]bool{}
	for i, result := range results {
		reservation := hold.Reservations[i]
		if result.Accepted {
			accepted = append(accepted, reservation)
		} else if hold.Bound == domain.BoundNone {
			return nil, nil, errs.New(errcodes.AmountOverflow, "the total of a limit does not fit in a 64-bit integer")
		}
		if !result.Accepted || result.Total > reservation.Ceiling {
			exceeded[reservation.Key] = true
		}
	}
	return accepted, exceeded, nil
}

// assess runs the rules of the version in force. With the mode off nothing runs.
func (c *Commands) assess(ctx context.Context, request domain.Request, inForce policyapi.InForce, now time.Time) (policyapi.Assessment, error) {
	if inForce.Version == 0 {
		return policyapi.Assessment{}, errs.New(errcodes.ContextNotBound, "no policy decides for this context")
	}
	if inForce.Mode == policyapi.ModeOff {
		return policyapi.Assessment{Verdict: policyapi.EffectAllow, Findings: []policyapi.Finding{}}, nil
	}
	compiled, err := c.store.LoadPolicy(ctx, inForce)
	if err != nil {
		return policyapi.Assessment{}, err
	}
	return compiled.Evaluate(request.ToInput(now)), nil
}

// checkTotals adds to assessment the limits the transaction would exceed, without taking anything.
func (c *Commands) checkTotals(ctx context.Context, contextName string, assessment *policyapi.Assessment) error {
	reservations := domain.ToReservations(assessment.Charges)
	if len(reservations) == 0 {
		return nil
	}
	totals, err := c.store.ReadTotals(ctx, contextName, reservations)
	if err != nil {
		return err
	}
	exceeded := map[string]bool{}
	for i, r := range reservations {
		if !r.Fits(totals[i]) {
			exceeded[r.Key] = true
		}
	}
	addExceeded(assessment, exceeded)
	return nil
}

// addExceeded goes through the charges, which are in the order of the policy, so that the findings are too.
func addExceeded(assessment *policyapi.Assessment, exceeded map[string]bool) {
	for _, charge := range assessment.Charges {
		if exceeded[charge.Key] {
			assessment.Add(charge.Exceed())
		}
	}
}

type Evaluation struct {
	InForce  policyapi.InForce
	Outcome  policyapi.Effect
	Verdict  policyapi.Effect
	Findings []policyapi.Finding
}

// Evaluate answers what a decision would be now. It reserves and records nothing.
func (c *Commands) Evaluate(ctx context.Context, request domain.Request, service string) (Evaluation, error) {
	if err := policyapi.CheckContextOwner(request.Context, service); err != nil {
		return Evaluation{}, err
	}
	var out Evaluation
	err := c.store.RunInTx(ctx, func(ctx context.Context) error {
		inForce, err := c.store.ReadInForce(ctx, request.Context)
		if err != nil {
			return err
		}
		assessment, err := c.assess(ctx, request, inForce, c.readNow())
		if err != nil {
			return err
		}
		if err = c.checkTotals(ctx, request.Context, &assessment); err != nil {
			return err
		}
		out = Evaluation{InForce: inForce, Outcome: assessment.Verdict, Verdict: assessment.Verdict, Findings: assessment.Findings}
		if inForce.Mode != policyapi.ModeEnforce {
			out.Outcome = policyapi.EffectAllow
		}
		return nil
	})
	return out, err
}
