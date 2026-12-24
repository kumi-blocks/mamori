package domain

import (
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/decisionapi"
	"github.com/kumi-blocks/mamori/internal/policy/domain"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

var noon = time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)

func limitOf(period domain.PeriodKind, ceiling int64, onExceed policyapi.Effect) domain.Limit {
	return domain.Limit{
		Code: "used", Measure: domain.MeasureAmount, Asset: "BRL", Period: period, Timezone: "UTC", Per: domain.ScopeAccount, Ceiling: ceiling,
		OnExceed: onExceed,
	}
}

func pastOf(at time.Time, amount int64) decisionapi.Past {
	return decisionapi.Past{
		ID: ids.NewV7(), AskedAt: at, Mode: policyapi.ModeEnforce, Verdict: policyapi.EffectAllow, Outcome: policyapi.EffectAllow,
		Status: decisionapi.StatusConfirmed, SettledAt: &at,
		Input: policyapi.Input{Asset: "BRL", Amount: amount, Source: map[string]string{policyapi.KeyAccount: "a"}, At: at},
	}
}

func settledAs(past decisionapi.Past, status decisionapi.Status, at time.Time) decisionapi.Past {
	past.Status, past.SettledAt = status, &at
	return past
}

func replay(t *testing.T, limit domain.Limit, mode policyapi.Mode, history ...decisionapi.Past) Report {
	t.Helper()
	run, err := NewReplay(Simulation{
		Draft: policyapi.Draft{Content: policyapi.Content{Limits: []domain.Limit{limit}}}, Mode: mode, From: noon, To: noon.Add(48 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, past := range history {
		if err = run.Add(past); err != nil {
			t.Fatal(err)
		}
	}
	report, err := run.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestTheLimitsFollowWhatHappened(t *testing.T) {
	at := func(minutes int) time.Time { return noon.Add(time.Duration(minutes) * time.Minute) }
	real50 := int64(50)
	smaller := pastOf(at(0), 100)
	smaller.ConfirmedAmount = &real50
	expires, full := at(1), int64(100)
	late := settledAs(pastOf(at(0), 100), decisionapi.StatusConfirmed, at(5))
	late.Late, late.ExpiresAt, late.ConfirmedAmount = true, &expires, &full
	denied := pastOf(at(0), 100)
	denied.Verdict, denied.Outcome, denied.Status = policyapi.EffectDeny, policyapi.EffectDeny, "denied"
	again := settledAs(pastOf(at(2), 100), decisionapi.StatusConfirmed, at(2))
	again.AskedAt = at(-10)
	approved := pastOf(at(0), 150)
	approved.Verdict = policyapi.EffectReview
	unguarded := approved
	unguarded.Unguarded = true
	advised := approved
	advised.Mode = policyapi.ModeAdvisory

	day := func(onExceed policyapi.Effect) domain.Limit { return limitOf(domain.PeriodDay, 100, onExceed) }
	tests := []struct {
		name    string
		limit   domain.Limit
		mode    policyapi.Mode
		history []decisionapi.Past
		changed int64
	}{
		{"a denied one uses nothing", day("deny"), "enforce", []decisionapi.Past{pastOf(at(0), 60), pastOf(at(1), 60), pastOf(at(2), 40)}, 1},
		{"in advisory it does", day("deny"), "advisory", []decisionapi.Past{pastOf(at(0), 60), pastOf(at(1), 60), pastOf(at(2), 40)}, 2},
		{"a release gives back", day("deny"), "enforce", []decisionapi.Past{settledAs(pastOf(at(0), 100), "released", at(1)), pastOf(at(1), 100)}, 0},
		{"not before it happens", day("deny"), "enforce", []decisionapi.Past{settledAs(pastOf(at(0), 100), "released", at(3)), pastOf(at(1), 100)}, 1},
		{"a confirm has the real amount", day("deny"), "enforce", []decisionapi.Past{smaller, pastOf(at(1), 50)}, 0},
		{"a late one is out between the two", day("deny"), "enforce", []decisionapi.Past{late, pastOf(at(6), 1)}, 1},
		{"and gives room meanwhile", day("deny"), "enforce", []decisionapi.Past{late, settledAs(pastOf(at(2), 100), "released", at(3))}, 0},
		{"one that never went on is taken as done", day("deny"), "enforce", []decisionapi.Past{denied, pastOf(at(1), 1)}, 2},
		{"a later attempt counts when it was made", day("deny"), "enforce", []decisionapi.Past{again, pastOf(at(1), 100)}, 1},
		{"an approved review uses the limit", day("review"), "enforce", []decisionapi.Past{approved, pastOf(at(1), 1)}, 1},
		{"one nobody approved does not", day("review"), "enforce", []decisionapi.Past{advised, pastOf(at(1), 1)}, 0},
		{"nor does one that happened without a decision", day("review"), "enforce", []decisionapi.Past{unguarded, pastOf(at(1), 1)}, 0},
		{"another day starts from zero", day("deny"), "enforce", []decisionapi.Past{pastOf(at(0), 100), pastOf(at(24*60), 100)}, 0},
		{"the month was already used", limitOf(domain.PeriodMonth, 100, "deny"), "enforce", []decisionapi.Past{pastOf(at(-24*60*10), 100), pastOf(at(0), 1)}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if report := replay(t, tt.limit, tt.mode, tt.history...); report.Changed != tt.changed {
				t.Fatalf("changed = %d, want %d: %+v", report.Changed, tt.changed, report)
			}
		})
	}
}

func TestTheReportKeepsTheLargestChanges(t *testing.T) {
	history := make([]decisionapi.Past, 0, 30)
	for n := range 30 {
		history = append(history, pastOf(noon.Add(time.Duration(n)*time.Second), int64(1000+(n*7)%30)))
	}
	report := replay(t, limitOf(domain.PeriodDay, 0, "deny"), "enforce", history...)
	asset := report.Assets[0]
	if report.Decisions != 30 || report.Changed != 30 || len(asset.Largest) != maxLargest {
		t.Fatalf("report = %+v", report)
	}
	for n, change := range asset.Largest {
		if change.Amount != int64(1029-n) {
			t.Fatalf("largest %d = %d", n, change.Amount)
		}
	}
	if len(asset.Verdicts) != 1 || asset.Verdicts[0].Amount != "30435" || report.Findings[0].Count != 30 {
		t.Fatalf("report = %+v", report)
	}
}

func TestAReplayStopsBeforeItTakesTooMuchMemory(t *testing.T) {
	run, err := NewReplay(Simulation{
		Draft: policyapi.Draft{Content: policyapi.Content{Limits: []domain.Limit{limitOf(domain.PeriodDay, 100, "deny")}}}, Mode: "enforce",
		From: noon, To: noon.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	run.limit = 10
	for n := range 20 {
		past := pastOf(noon.Add(time.Duration(n)*time.Second), 1)
		past.Input.Source = map[string]string{policyapi.KeyAccount: strconv.Itoa(n)}
		if err = run.Add(past); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestADecisionWithoutDataIsInNoOtherNumber(t *testing.T) {
	content := policyapi.Content{
		Rules:  []domain.Rule{{Code: "risk", Expression: `metadata.risk == "high"`, Effect: policyapi.EffectDeny}},
		Limits: []domain.Limit{limitOf(domain.PeriodDay, 100, policyapi.EffectDeny)},
	}
	run, err := NewReplay(Simulation{Draft: policyapi.Draft{Content: content}, Mode: policyapi.ModeEnforce, From: noon, To: noon.Add(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	blind := pastOf(noon, 60)
	blind.Input.Dropped = &policyapi.Dropped{Names: []string{"risk"}}
	refused := blind
	refused.Input.At, refused.AskedAt = noon.Add(time.Minute), noon.Add(time.Minute)
	refused.Verdict, refused.Outcome, refused.Status = policyapi.EffectDeny, policyapi.EffectDeny, "denied"
	before := blind
	before.Input.At, before.AskedAt = noon.Add(-13*time.Hour), noon.Add(-13*time.Hour)
	fits, exceeds := pastOf(noon.Add(2*time.Minute), 40), pastOf(noon.Add(3*time.Minute), 1)
	for _, past := range []*decisionapi.Past{&fits, &exceeds} {
		past.Input.Metadata = map[string]string{"risk": "low"}
	}
	for _, past := range []decisionapi.Past{before, blind, refused, fits, exceeds} {
		if err = run.Add(past); err != nil {
			t.Fatal(err)
		}
	}
	report, err := run.Finish()
	if err != nil {
		t.Fatal(err)
	}
	if report.WithoutData != 2 || len(report.MissingKeys) != 1 || report.MissingKeys[0] != "risk" {
		t.Errorf("without data = %d %v, want 2 for risk", report.WithoutData, report.MissingKeys)
	}
	// The one that went on took 60 of the 100. The refused one took nothing.
	if report.Decisions != 2 || report.Changed != 1 {
		t.Errorf("%d decisions with %d changed, want 2 with 1", report.Decisions, report.Changed)
	}
}
