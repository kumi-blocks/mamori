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

// Commands decide requests and settle what they reserved.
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
}

type DecideOutput struct {
	Decision domain.Decision
	Replayed bool

	lapsed bool
}

// Decide answers a request and reserves its limits. The same key with the same request gets the answer it already has,
// or a new attempt when that answer holds nothing anymore.
func (c *Commands) Decide(ctx context.Context, in DecideInput) (DecideOutput, error) {
	if err := policyapi.CheckContext(in.Request.Context); err != nil {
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
		return c.evaluate(ctx, decision, in.Request, opening.InForce, now, c.store.CreateDecision)
	}
	existing := *opening.Existing
	if !bytes.Equal(existing.RequestHash, hash) {
		return DecideOutput{}, errs.New(errs.IdempotencyKeyReused, "")
	}
	if existing.IsLapsed(now) {
		return DecideOutput{lapsed: true}, c.expireOwn(ctx, existing, now)
	}
	if !existing.CanDecideAgain() {
		return DecideOutput{Decision: existing, Replayed: true}, nil
	}
	locked, _, err := c.store.LockDecision(ctx, existing.ID, in.Key.ClientID)
	if err != nil {
		return DecideOutput{}, err
	}
	if !locked.CanDecideAgain() {
		return DecideOutput{Decision: locked, Replayed: true}, nil
	}
	return c.evaluate(ctx, locked, in.Request, opening.InForce, now, c.store.SaveAttempt)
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

type saveFunc func(ctx context.Context, decision domain.Decision, request domain.Request, reservations []domain.Reservation) error

func (c *Commands) evaluate(ctx context.Context, decision domain.Decision, request domain.Request, inForce policyapi.InForce, now time.Time, save saveFunc) (DecideOutput, error) {
	assessment, err := c.assess(ctx, request, inForce, now)
	if err != nil {
		return DecideOutput{}, err
	}
	reservations := domain.ToReservations(assessment.Charges)
	reserved, err := c.reserve(ctx, request.Context, inForce.Mode, &assessment, reservations)
	if err != nil {
		return DecideOutput{}, err
	}
	decision.Decide(inForce, assessment.Verdict, assessment.Findings, request.ExpiresIn, now)
	if err = save(ctx, decision, request, reserved); err != nil {
		return DecideOutput{}, err
	}
	if decision.Outcome != policyapi.EffectAllow {
		if err = c.store.RecordOutcome(ctx, decision); err != nil {
			return DecideOutput{}, err
		}
	}
	return DecideOutput{Decision: decision}, nil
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

// reserve takes the limits of the decision and adds to assessment the ones it exceeded. It answers what the decision
// holds: everything, or nothing when it is not an allow.
func (c *Commands) reserve(ctx context.Context, contextName string, mode policyapi.Mode, assessment *policyapi.Assessment, reservations []domain.Reservation) ([]domain.Reservation, error) {
	if len(reservations) == 0 {
		return nil, nil
	}
	if mode == policyapi.ModeAdvisory {
		return reservations, c.countPastCeiling(ctx, contextName, assessment, reservations)
	}
	switch assessment.Verdict {
	case policyapi.EffectDeny:
		return nil, nil
	case policyapi.EffectReview:
		return nil, c.checkTotals(ctx, contextName, assessment, reservations)
	}
	results, err := c.store.Reserve(ctx, contextName, reservations, domain.BoundCeiling)
	if err != nil {
		return nil, err
	}
	accepted := make([]domain.Reservation, 0, len(reservations))
	exceeded := map[string]bool{}
	for i, result := range results {
		if result.Accepted {
			accepted = append(accepted, reservations[i])
			continue
		}
		exceeded[reservations[i].Key] = true
	}
	if len(exceeded) == 0 {
		return reservations, nil
	}
	addExceeded(assessment, exceeded)
	return nil, c.store.ReturnReserved(ctx, contextName, accepted)
}

func (c *Commands) countPastCeiling(ctx context.Context, contextName string, assessment *policyapi.Assessment, reservations []domain.Reservation) error {
	results, err := c.store.Reserve(ctx, contextName, reservations, domain.BoundNone)
	if err != nil {
		return err
	}
	exceeded := map[string]bool{}
	for i, result := range results {
		if !result.Accepted {
			return errs.New(errcodes.AmountOverflow, "the total of a limit does not fit in a 64-bit integer")
		}
		exceeded[reservations[i].Key] = result.Total > reservations[i].Ceiling
	}
	addExceeded(assessment, exceeded)
	return nil
}

func (c *Commands) checkTotals(ctx context.Context, contextName string, assessment *policyapi.Assessment, reservations []domain.Reservation) error {
	totals, err := c.store.ReadTotals(ctx, contextName, reservations)
	if err != nil {
		return err
	}
	exceeded := map[string]bool{}
	for i, r := range reservations {
		exceeded[r.Key] = !r.Fits(totals[i])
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
func (c *Commands) Evaluate(ctx context.Context, request domain.Request) (Evaluation, error) {
	if err := policyapi.CheckContext(request.Context); err != nil {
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
		if reservations := domain.ToReservations(assessment.Charges); len(reservations) > 0 {
			if err = c.checkTotals(ctx, request.Context, &assessment, reservations); err != nil {
				return err
			}
		}
		out = Evaluation{InForce: inForce, Outcome: assessment.Verdict, Verdict: assessment.Verdict, Findings: assessment.Findings}
		if inForce.Mode != policyapi.ModeEnforce {
			out.Outcome = policyapi.EffectAllow
		}
		return nil
	})
	return out, err
}
