package domain

import (
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

type Resolution string

const (
	ResolutionApproved Resolution = "approved"
	ResolutionRefused  Resolution = "refused"
)

// Review is what a person answered to one attempt. A review nobody answered has none.
type Review struct {
	Resolution Resolution
	Reason     string
	ReviewedBy string
	ReviewedAt time.Time
}

// repeats is true for the same answer of the same person.
func (r Review) repeats(other Review) bool {
	return r.Resolution == other.Resolution && r.ReviewedBy == other.ReviewedBy
}

// Reviewed is a decision with what was asked and what a person answered to its current attempt.
type Reviewed struct {
	Decision Decision
	// Request is nil after its retention.
	Request *Request
	Review  *Review
}

// Resolve applies the answer of a person. It answers false when the same person had already given it.
func (r *Reviewed) Resolve(attempt int64, review Review) (bool, error) {
	d := &r.Decision
	if err := d.checkAttempt(attempt); err != nil {
		return false, err
	}
	if r.Review != nil {
		if r.Review.repeats(review) {
			return false, nil
		}
		return false, errs.Newf(errcodes.DecisionNotOpen, "the review was already %s", r.Review.Resolution)
	}
	if d.Status != StatusInReview {
		return false, d.refuseStatus()
	}
	if d.IsLapsed(review.ReviewedAt) {
		return false, errs.New(errcodes.DecisionNotOpen, "the review expired")
	}
	if review.Resolution == ResolutionRefused {
		d.Outcome, d.ExpiresAt = policyapi.EffectDeny, nil
		d.settle(StatusDenied, review.ReviewedAt)
		r.Review = &review
		return true, nil
	}
	if r.Request.InitiatorID != "" && r.Request.InitiatorID == review.ReviewedBy {
		return false, errs.New(errcodes.SelfApproval, "")
	}
	d.Outcome, d.Status = policyapi.EffectAllow, StatusReserved
	d.expireAt(review.ReviewedAt.Add(max(r.Request.ExpiresIn, MinApprovedReservation)))
	r.Review = &review
	return true, nil
}
