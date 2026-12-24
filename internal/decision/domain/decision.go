package domain

import (
	"slices"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

type Status string

const (
	StatusReserved  Status = "reserved"
	StatusInReview  Status = "in_review"
	StatusDenied    Status = "denied"
	StatusConfirmed Status = "confirmed"
	StatusReleased  Status = "released"
	StatusExpired   Status = "expired"
)

// transitions is every move a decision can make. An expired or released decision is evaluated again when its request is
// repeated, and may get any answer. So is a reserved one when a service sends another request with its key. An expired one
// can also be confirmed late.
var transitions = map[Status][]Status{
	StatusReserved: {StatusConfirmed, StatusReleased, StatusExpired, StatusReserved, StatusInReview, StatusDenied},
	StatusInReview: {StatusReserved, StatusDenied, StatusExpired},
	StatusExpired:  {StatusConfirmed, StatusReserved, StatusInReview, StatusDenied},
	StatusReleased: {StatusReserved, StatusInReview, StatusDenied},
}

func (s Status) canBecome(next Status) bool {
	return slices.Contains(transitions[s], next)
}

// Answer is the one field a caller obeys.
type Answer string

const (
	AnswerAllow   Answer = "allow"
	AnswerReview  Answer = "review"
	AnswerDeny    Answer = "deny"
	AnswerSettled Answer = "settled"
	AnswerNone    Answer = "none"
)

// Decision is what was answered to one request and what became of it. Attempt goes up each time it is evaluated again.
type Decision struct {
	ID             ids.UUID
	ClientID       string
	IdempotencyKey string
	RequestHash    []byte

	Context   string
	Operation string
	Asset     string
	Amount    int64

	PolicyID      ids.UUID
	PolicyVersion int64
	Mode          policyapi.Mode

	Status   Status
	Attempt  int64
	Outcome  policyapi.Effect
	Verdict  policyapi.Effect
	Findings []policyapi.Finding

	Late            bool
	ConfirmedAmount *int64
	CreatedAt       time.Time
	DecidedAt       time.Time
	ExpiresAt       *time.Time
	SettledAt       *time.Time
	// Unguarded is set when the transaction happened without a decision.
	Unguarded *Unguarded
}

func NewDecision(id ids.UUID, key Key, hash []byte, request Request, now time.Time) Decision {
	return Decision{
		ID: id, ClientID: key.ClientID, IdempotencyKey: key.Value, RequestHash: hash, Context: request.Context,
		Operation: request.Operation, Asset: request.Asset, Amount: request.Amount, CreatedAt: now,
		Unguarded: request.Unguarded,
	}
}

// Decide starts an attempt with what the policy in force said. In advisory mode the caller always proceeds, so the
// outcome is allow and only the verdict tells the truth.
func (d *Decision) Decide(inForce policyapi.InForce, assessment policyapi.Assessment, reservation time.Duration, now time.Time) {
	d.PolicyID, d.PolicyVersion, d.Mode = inForce.PolicyID, inForce.Version, inForce.Mode
	d.Verdict, d.Findings, d.Outcome = assessment.Verdict, assessment.Findings, assessment.Verdict
	if d.Mode != policyapi.ModeEnforce {
		d.Outcome = policyapi.EffectAllow
	}
	d.Attempt++
	d.DecidedAt, d.ExpiresAt, d.SettledAt = now, nil, nil
	switch d.Outcome {
	case policyapi.EffectDeny:
		d.Status = StatusDenied
	case policyapi.EffectReview:
		d.Status = StatusInReview
		d.expireAt(now.Add(assessment.ReviewWindow))
	default:
		d.Status = StatusReserved
		d.expireAt(now.Add(reservation))
	}
}

// RecordUnguarded keeps a transaction that already happened, with what the policy would have said.
func (d *Decision) RecordUnguarded(inForce policyapi.InForce, assessment policyapi.Assessment, now time.Time) {
	d.PolicyID, d.PolicyVersion, d.Mode = inForce.PolicyID, inForce.Version, inForce.Mode
	d.Verdict, d.Findings, d.Outcome = assessment.Verdict, assessment.Findings, policyapi.EffectAllow
	d.Attempt, d.DecidedAt = 1, now
	amount := d.Amount
	d.ConfirmedAmount = &amount
	d.settle(StatusConfirmed, now)
}

func (d *Decision) expireAt(at time.Time) { d.ExpiresAt = &at }

// CanDecideAgain is true when the request holds nothing anymore, so repeating it needs a new answer.
func (d Decision) CanDecideAgain() bool {
	return d.Status == StatusExpired || d.Status == StatusReleased
}

// CanGiveWay is true when another request with the key of the decision may take its place. A deny, an open review and a
// transaction that happened stay: a new request must not reopen the first, change what a person is reading or hide the last.
func (d Decision) CanGiveWay() bool { return d.Status == StatusReserved }

// Replace puts another request under the key of the decision. Decide then answers it.
func (d *Decision) Replace(hash []byte, request Request) {
	d.RequestHash, d.Operation, d.Asset, d.Amount = hash, request.Operation, request.Asset, request.Amount
}

// IsLapsed is true from the deadline until the expiry worker gets to the decision.
func (d Decision) IsLapsed(now time.Time) bool {
	return d.Status.canBecome(StatusExpired) && d.ExpiresAt != nil && !now.Before(*d.ExpiresAt)
}

// AnswerAt is what the caller should do now. An allow whose reservation is gone is never repeated.
func (d Decision) AnswerAt(now time.Time) Answer {
	if d.IsLapsed(now) {
		return AnswerNone
	}
	switch d.Status {
	case StatusReserved:
		return AnswerAllow
	case StatusInReview:
		return AnswerReview
	case StatusDenied:
		return AnswerDeny
	case StatusConfirmed:
		return AnswerSettled
	default:
		return AnswerNone
	}
}

// Settlement is what a change of status does to the counters of the decision.
type Settlement int

const (
	// SettleNothing repeats an answer that was already given.
	SettleNothing Settlement = iota
	// SettleReserved takes the value out of the reserved part, and into the confirmed one when it is a confirm.
	SettleReserved
	// SettleAfterExpiry only adds to the confirmed part: the expiry already returned the reservation.
	SettleAfterExpiry
)

// Confirm records that the transaction happened, with the real amount or the decided one. After the deadline it is still
// accepted and marked late: the money already moved, and refusing would leave the counter lying.
func (d *Decision) Confirm(attempt int64, amount *int64, now time.Time) (Settlement, error) {
	if err := d.checkAttempt(attempt); err != nil {
		return SettleNothing, err
	}
	if d.Status == StatusConfirmed {
		if amount != nil && *amount != *d.ConfirmedAmount {
			return SettleNothing, errs.New(errcodes.DecisionNotOpen, "the decision was already confirmed with another amount")
		}
		return SettleNothing, nil
	}
	if !d.Status.canBecome(StatusConfirmed) || d.Outcome != policyapi.EffectAllow {
		return SettleNothing, d.refuseStatus()
	}
	settlement := SettleReserved
	if d.Status == StatusExpired {
		settlement = SettleAfterExpiry
	}
	d.Late = d.Status == StatusExpired || d.IsLapsed(now)
	confirmed := d.Amount
	if amount != nil {
		confirmed = *amount
	}
	d.ConfirmedAmount = &confirmed
	d.settle(StatusConfirmed, now)
	return settlement, nil
}

// Release records that the transaction did not happen. After the deadline there is nothing left to return, and the
// decision stays expired.
func (d *Decision) Release(attempt int64, now time.Time) (Settlement, error) {
	if err := d.checkAttempt(attempt); err != nil {
		return SettleNothing, err
	}
	switch {
	case d.Status == StatusReleased || d.Status == StatusExpired:
		return SettleNothing, nil
	case d.IsLapsed(now):
		d.settle(StatusExpired, now)
	case !d.Status.canBecome(StatusReleased):
		return SettleNothing, d.refuseStatus()
	default:
		d.settle(StatusReleased, now)
	}
	return SettleReserved, nil
}

// Expire ends a reservation nobody settled, or a review nobody answered.
func (d *Decision) Expire(now time.Time) Settlement {
	if !d.IsLapsed(now) {
		return SettleNothing
	}
	d.settle(StatusExpired, now)
	return SettleReserved
}

// IsReviewExpired is true when the attempt ended because nobody answered its review.
func (d Decision) IsReviewExpired() bool {
	return d.Status == StatusExpired && d.Outcome == policyapi.EffectReview
}

func (d *Decision) settle(status Status, now time.Time) {
	d.Status = status
	d.SettledAt = &now
}

func (d Decision) checkAttempt(attempt int64) error {
	if d.Attempt != attempt {
		return errs.Newf(errcodes.AttemptMismatch, "the current attempt is %d", d.Attempt)
	}
	return nil
}

func (d Decision) refuseStatus() error {
	return errs.Newf(errcodes.DecisionNotOpen, "the decision is %s", d.Status)
}
