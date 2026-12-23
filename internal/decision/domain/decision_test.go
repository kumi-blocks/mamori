package domain

import (
	"math"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

var start = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

func decide(mode policyapi.Mode, verdict policyapi.Effect) Decision {
	d := NewDecision(ids.NewV7(), Key{ClientID: "gateway", Value: "k"}, nil, Request{Amount: 100}, start)
	d.Decide(policyapi.InForce{Mode: mode, Version: 1}, policyapi.Assessment{Verdict: verdict, ReviewWindow: policyapi.DefaultReviewWindow}, DefaultReservation, start)
	return d
}

func withStatus(status Status) Decision {
	verdict := policyapi.EffectAllow
	switch status {
	case StatusDenied:
		verdict = policyapi.EffectDeny
	case StatusInReview:
		verdict = policyapi.EffectReview
	}
	d := decide(policyapi.ModeEnforce, verdict)
	switch status {
	case StatusConfirmed:
		_, _ = d.Confirm(1, nil, start)
	case StatusReleased:
		_, _ = d.Release(1, start)
	case StatusExpired:
		d.Expire(*d.ExpiresAt)
	}
	return d
}

func TestEveryStatusAnswersEverySettlement(t *testing.T) {
	type result struct {
		status     Status
		settlement Settlement
		refused    bool
	}
	soon, afterDeadline := start.Add(time.Minute), start.Add(policyapi.DefaultReviewWindow)
	tests := []struct {
		from    Status
		at      time.Time
		answer  Answer
		again   bool
		confirm result
		release result
		expire  result
		late    bool
	}{
		{
			from: StatusReserved, at: soon, answer: AnswerAllow,
			confirm: result{status: StatusConfirmed, settlement: SettleReserved},
			release: result{status: StatusReleased, settlement: SettleReserved},
			expire:  result{status: StatusReserved},
		},
		{
			from: StatusReserved, at: afterDeadline, answer: AnswerNone, late: true,
			confirm: result{status: StatusConfirmed, settlement: SettleReserved},
			release: result{status: StatusExpired, settlement: SettleReserved},
			expire:  result{status: StatusExpired, settlement: SettleReserved},
		},
		{
			from: StatusInReview, at: soon, answer: AnswerReview,
			confirm: result{status: StatusInReview, refused: true},
			release: result{status: StatusInReview, refused: true},
			expire:  result{status: StatusInReview},
		},
		{
			from: StatusInReview, at: afterDeadline, answer: AnswerNone,
			confirm: result{status: StatusInReview, refused: true},
			release: result{status: StatusExpired, settlement: SettleReserved},
			expire:  result{status: StatusExpired, settlement: SettleReserved},
		},
		{
			from: StatusDenied, at: afterDeadline, answer: AnswerDeny,
			confirm: result{status: StatusDenied, refused: true},
			release: result{status: StatusDenied, refused: true},
			expire:  result{status: StatusDenied},
		},
		{
			from: StatusConfirmed, at: afterDeadline, answer: AnswerSettled,
			confirm: result{status: StatusConfirmed},
			release: result{status: StatusConfirmed, refused: true},
			expire:  result{status: StatusConfirmed},
		},
		{
			from: StatusReleased, at: soon, answer: AnswerNone, again: true,
			confirm: result{status: StatusReleased, refused: true},
			release: result{status: StatusReleased},
			expire:  result{status: StatusReleased},
		},
		{
			from: StatusExpired, at: afterDeadline, answer: AnswerNone, again: true, late: true,
			confirm: result{status: StatusConfirmed, settlement: SettleAfterExpiry},
			release: result{status: StatusExpired},
			expire:  result{status: StatusExpired},
		},
	}
	for _, tt := range tests {
		t.Run(string(tt.from)+" at "+tt.at.Sub(start).String(), func(t *testing.T) {
			d := withStatus(tt.from)
			if d.Status != tt.from {
				t.Fatalf("status = %s", d.Status)
			}
			if got := d.AnswerAt(tt.at); got != tt.answer {
				t.Errorf("answer = %s, want %s", got, tt.answer)
			}
			if got := d.CanDecideAgain(); got != tt.again {
				t.Errorf("can decide again = %v", got)
			}
			check := func(name string, d Decision, got Settlement, err error, want result) {
				if d.Status != want.status || got != want.settlement || errs.HasCode(err, errcodes.DecisionNotOpen) != want.refused {
					t.Errorf("%s = %s, %v, %v, want %+v", name, d.Status, got, err, want)
				}
			}
			confirmed := d
			got, err := confirmed.Confirm(1, nil, tt.at)
			check("confirm", confirmed, got, err, tt.confirm)
			if confirmed.Late != tt.late {
				t.Errorf("late = %v", confirmed.Late)
			}
			released := d
			got, err = released.Release(1, tt.at)
			check("release", released, got, err, tt.release)
			expired := d
			check("expire", expired, expired.Expire(tt.at), nil, tt.expire)
		})
	}
}

func TestConfirmIsForOneAttemptAndOneAmount(t *testing.T) {
	d := decide(policyapi.ModeEnforce, policyapi.EffectAllow)
	used, other := int64(80), int64(90)
	if _, err := d.Confirm(2, &used, start); !errs.HasCode(err, errcodes.AttemptMismatch) {
		t.Fatalf("another attempt = %v", err)
	}
	if _, err := d.Confirm(1, &used, start); err != nil || *d.ConfirmedAmount != used {
		t.Fatalf("confirm = %v", err)
	}
	if settlement, err := d.Confirm(1, &used, start); err != nil || settlement != SettleNothing {
		t.Fatalf("the same confirm again = %v, %v", settlement, err)
	}
	if _, err := d.Confirm(1, &other, start); !errs.HasCode(err, errcodes.DecisionNotOpen) {
		t.Fatalf("another amount = %v", err)
	}
}

func TestOnlyEnforceBlocks(t *testing.T) {
	for _, mode := range []policyapi.Mode{policyapi.ModeAdvisory, policyapi.ModeOff} {
		d := decide(mode, policyapi.EffectDeny)
		if d.Outcome != policyapi.EffectAllow || d.Verdict != policyapi.EffectDeny || d.Status != StatusReserved {
			t.Errorf("%s = %s, %s, %s", mode, d.Outcome, d.Verdict, d.Status)
		}
	}
}

func TestReservationsAreOrderedAndDoNotOverflow(t *testing.T) {
	day := time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)
	got := ToReservations([]policyapi.Charge{
		{Key: "b", Subject: "1", Period: day}, {Key: "a", Subject: "2", Period: day}, {Key: "a", Subject: "1", Period: day},
	})
	if got[0].Key+got[0].Subject+got[1].Key+got[1].Subject+got[2].Key != "a1a2b" {
		t.Errorf("order = %+v", got)
	}
	full := Reservation{Value: math.MaxInt64, Ceiling: math.MaxInt64}
	if !full.Fits(0) || full.Fits(1) || full.Fits(math.MaxInt64) {
		t.Error("a counter near the largest integer took more than its ceiling")
	}
}
