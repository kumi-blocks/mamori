package domain

import (
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/mamori/internal/errcodes"
)

func TestAPersonAnswersAReviewOnce(t *testing.T) {
	soon, deadline := start.Add(time.Hour), start.Add(24*time.Hour)
	answer := func(resolution Resolution, by string, at time.Time) Review {
		return Review{Resolution: resolution, ReviewedBy: by, ReviewedAt: at}
	}
	approved, refused := answer(ResolutionApproved, "ana", soon), answer(ResolutionRefused, "ana", soon)
	tests := []struct {
		name     string
		from     Status
		given    *Review
		attempt  int64
		answer   Review
		expires  time.Duration
		want     errs.Definition
		repeated bool
		outcome  Answer
		until    time.Duration
	}{
		{name: "approve", from: StatusInReview, attempt: 1, answer: approved, outcome: AnswerAllow, until: 24 * time.Hour},
		{name: "approve a long hold", from: StatusInReview, attempt: 1, answer: approved, expires: 72 * time.Hour, outcome: AnswerAllow, until: 72 * time.Hour},
		{name: "refuse", from: StatusInReview, attempt: 1, answer: refused, outcome: AnswerDeny},
		{name: "refuse one's own", from: StatusInReview, attempt: 1, answer: answer(ResolutionRefused, "bia", soon), outcome: AnswerDeny},
		{name: "approve one's own", from: StatusInReview, attempt: 1, answer: answer(ResolutionApproved, "bia", soon), want: errcodes.SelfApproval},
		{name: "another attempt", from: StatusInReview, attempt: 2, answer: approved, want: errcodes.AttemptMismatch},
		{name: "at the deadline", from: StatusInReview, attempt: 1, answer: answer(ResolutionApproved, "ana", deadline), want: errcodes.DecisionNotOpen},
		{name: "not in review", from: StatusReserved, attempt: 1, answer: approved, want: errcodes.DecisionNotOpen},
		{name: "approve twice", from: StatusReserved, given: &approved, attempt: 1, answer: approved, repeated: true, outcome: AnswerAllow},
		{name: "approve after another person", from: StatusReserved, given: &approved, attempt: 1, answer: answer(ResolutionApproved, "caio", soon), want: errcodes.DecisionNotOpen},
		{name: "refuse what was approved", from: StatusReserved, given: &approved, attempt: 1, answer: refused, want: errcodes.DecisionNotOpen},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reviewed := Reviewed{Decision: withStatus(tt.from), Request: &Request{InitiatorID: "bia", ExpiresIn: tt.expires}, Review: tt.given}
			before := reviewed.Decision.Status
			changed, err := reviewed.Resolve(tt.attempt, tt.answer)
			if tt.want.Code != "" {
				if !errs.HasCode(err, tt.want) || reviewed.Decision.Status != before {
					t.Fatalf("status = %s, err = %v, want %s", reviewed.Decision.Status, err, tt.want.Code)
				}
				return
			}
			if err != nil || changed == tt.repeated {
				t.Fatalf("changed = %v, err = %v", changed, err)
			}
			if got := reviewed.Decision.AnswerAt(start.Add(time.Minute)); got != tt.outcome {
				t.Errorf("outcome = %s, want %s", got, tt.outcome)
			}
			if tt.until > 0 && !reviewed.Decision.ExpiresAt.Equal(soon.Add(tt.until)) {
				t.Errorf("expires at %s, want %s after the approval", reviewed.Decision.ExpiresAt, tt.until)
			}
		})
	}
}
