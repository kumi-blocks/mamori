package domain

import (
	"cmp"
	"container/heap"
	"errors"
	"time"

	"github.com/kumi-blocks/mamori/internal/decision/decisionapi"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// maxEntries bounds the memory of a simulation: one entry per account or group of each limit, and per change that waits
// for its time.
const maxEntries = 1_000_000

var ErrTooLarge = errors.New("simulation: too many accounts or assets")

// step is one thing that happened: a decision, or what a decision gave back to the limits later. Later ones wait for the
// decisions asked before them, which come in the order they were asked.
type step struct {
	at       time.Time
	order    int64
	decision *decisionapi.Past
	charges  []policyapi.Charge
	// amount and count are what the step adds to the counters of charges.
	amount, count int64
}

type steps []step

func (s steps) Len() int { return len(s) }
func (s steps) Less(i, j int) bool {
	a, b := s[i], s[j]
	if c := a.at.Compare(b.at); c != 0 {
		return c < 0
	}
	if (a.decision == nil) != (b.decision == nil) {
		return a.decision == nil
	}
	return cmp.Less(a.order, b.order)
}
func (s steps) Swap(i, j int) { s[i], s[j] = s[j], s[i] }
func (s *steps) Push(x any)   { *s = append(*s, x.(step)) }
func (s *steps) Pop() any {
	last := len(*s) - 1
	out := (*s)[last]
	(*s)[last] = step{}
	*s = (*s)[:last]
	return out
}

// Replay is one run of a simulation. It takes the past in the order it was asked and keeps the counters the draft would
// have had, so nothing it does touches the ones of the tenant.
type Replay struct {
	compiled *policyapi.Compiled
	enforce  bool
	from, to time.Time
	pending  steps
	order    int64
	counters counters
	tally    tally
	limit    int
}

func NewReplay(simulation Simulation) (*Replay, error) {
	compiled, err := simulation.Draft.Content.Compile()
	if err != nil {
		return nil, err
	}
	return &Replay{
		compiled: compiled, enforce: simulation.Mode == policyapi.ModeEnforce, from: simulation.From, to: simulation.To,
		counters: counters{periods: map[string]map[time.Time]map[string]int64{}}, tally: newTally(), limit: maxEntries,
	}, nil
}

// ReadStart is where the past has to be read from: the counters of a limit per month are already partly used when the
// range starts in the middle of one.
func (s Simulation) ReadStart() time.Time { return s.From.Add(-s.Draft.Content.ReadLongestPeriod()) }

// Add takes the next decision that was asked.
func (r *Replay) Add(past decisionapi.Past) error {
	r.push(step{at: past.Input.At, decision: &past})
	return r.run(func(at time.Time) bool { return at.Before(past.AskedAt) })
}

// Finish ends the replay when there is nothing more to add.
func (r *Replay) Finish() (Report, error) {
	if err := r.run(func(at time.Time) bool { return at.Before(r.to) }); err != nil {
		return Report{}, err
	}
	return r.tally.build(), nil
}

func (r *Replay) push(next step) {
	r.order++
	next.order = r.order
	heap.Push(&r.pending, next)
}

func (r *Replay) run(isDue func(at time.Time) bool) error {
	for len(r.pending) > 0 && isDue(r.pending[0].at) {
		next, _ := heap.Pop(&r.pending).(step)
		if next.decision == nil {
			r.counters.addAll(next.charges, next.amount, next.count)
			continue
		}
		if err := r.decide(*next.decision); err != nil {
			return err
		}
	}
	if r.counters.size+len(r.pending) > r.limit {
		return ErrTooLarge
	}
	return nil
}

func (r *Replay) decide(past decisionapi.Past) error {
	assessment := r.compiled.Evaluate(past.Input)
	charges := assessment.Charges
	inRange := !past.Input.At.Before(r.from) && past.Input.At.Before(r.to)
	if keys, missing := r.compiled.FindMissing(past.Input); missing {
		// Nobody knows what the draft would say, so the limits take what happened.
		if len(charges) > 0 && (!r.enforce || past.Outcome == policyapi.EffectAllow) {
			r.counters.addAll(charges, past.Input.Amount, 1)
			r.follow(past, charges)
		}
		if inRange {
			r.tally.addMissing(keys)
		}
		return nil
	}
	if !r.enforce || assessment.Verdict != policyapi.EffectDeny {
		for _, charge := range charges {
			if r.counters.read(charge) > charge.Ceiling-charge.Value {
				assessment.Add(charge.Exceed())
			}
		}
	}
	if len(charges) > 0 && r.takes(past, assessment.Verdict) {
		r.counters.addAll(charges, past.Input.Amount, 1)
		r.follow(past, charges)
	}
	if !inRange {
		return nil
	}
	return r.tally.add(past, assessment)
}

// takes is whether the transaction uses the limits. In advisory mode every one does. In enforce mode one that the draft
// sends to review does only when a person approved it at the time.
func (r *Replay) takes(past decisionapi.Past, verdict policyapi.Effect) bool {
	switch {
	case !r.enforce || verdict == policyapi.EffectAllow:
		return true
	case verdict == policyapi.EffectReview:
		return past.WasApproved()
	default:
		return false
	}
}

// follow repeats what the app did after an allow. When it never had one, nobody knows: the transaction is taken as done.
func (r *Replay) follow(past decisionapi.Past, charges []policyapi.Charge) {
	if past.Outcome != policyapi.EffectAllow || past.SettledAt == nil {
		return
	}
	amount, settled := past.Input.Amount, *past.SettledAt
	switch past.Status {
	case decisionapi.StatusReleased, decisionapi.StatusExpired:
		r.push(step{at: settled, charges: charges, amount: -amount, count: -1})
	case decisionapi.StatusConfirmed:
		confirmed := amount
		if past.ConfirmedAmount != nil {
			confirmed = *past.ConfirmedAmount
		}
		if past.Late && past.ExpiresAt != nil && past.ExpiresAt.Before(settled) {
			r.push(step{at: *past.ExpiresAt, charges: charges, amount: -amount, count: -1})
			r.push(step{at: settled, charges: charges, amount: confirmed, count: 1})
		} else if confirmed != amount {
			r.push(step{at: settled, charges: charges, amount: confirmed - amount})
		}
	}
}
