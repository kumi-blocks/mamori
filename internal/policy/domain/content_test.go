package domain

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestValidateRefusesRulesThatCannotDecide(t *testing.T) {
	tests := []struct {
		name       string
		asset      string
		expression string
		want       string
	}{
		{name: "reads what the request has", asset: "BRL", expression: `amount > 1000 && source.account == "a" && time.getHours("America/Sao_Paulo") < 6`},
		{name: "tests an optional field", expression: `has(source.group) && source["group"] == "vip" && "id" in initiator`},
		{name: "searches the metadata", expression: `metadata.exists(k, k.startsWith("risk") && metadata[k] == "high")`},
		{name: "does not compile", expression: `amount >`, want: "Syntax error"},
		{name: "has an unknown variable", expression: `balance > 1`, want: "undeclared reference"},
		{name: "does not answer a bool", expression: `asset`, want: "must answer true or false"},
		{name: "may not answer a bool", expression: `dyn(asset)`, want: "must answer true or false"},
		{name: "reads amount without an asset", expression: `amount > 1000`, want: "must name its asset"},
		{name: "reads an unknown field", expression: `source.acount == "a"`, want: `no field "acount"`},
		{name: "reads an unknown field by index", expression: `destination["bank"] == "a"`, want: `no field "bank"`},
		{name: "tests an unknown field", expression: `has(initiator.name)`, want: `no field "name"`},
		{name: "looks for an unknown field", expression: `"bank" in source`, want: `no field "bank"`},
		{name: "computes the field", expression: `source["acc" + "ount"] == "a"`, want: "read by one of its keys"},
		{name: "uses the whole map", expression: `size(source) > 1`, want: "read by one of its keys"},
		{name: "converts a constant that is not a number", expression: `int("abc") > 1`, want: "type conversion error"},
		{name: "converts a constant inside a condition", expression: `asset == "BRL" && int("abc") > 1`, want: "type conversion error"},
		{name: "costs too much", expression: `metadata.all(a, metadata.all(b, metadata.all(c, metadata[a] + metadata[b] != metadata[c])))`, want: "over the ceiling"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Content{Rules: []Rule{{Code: "r", Asset: tt.asset, Expression: tt.expression, Effect: EffectDeny}}}.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err = (Content{Rules: []Rule{{Code: "r", Asset: tt.asset, Expression: tt.expression, Effect: EffectDeny}}}).Compile(); err != nil {
					t.Fatalf("valid and does not compile: %v", err)
				}
				return
			}
			var invalid *InvalidContentError
			if !errors.As(err, &invalid) || invalid.Problems[0].Field != "rules[0].expression" || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q on rules[0].expression", err, tt.want)
			}
		})
	}
}

func TestValidateNamesEachWrongLimit(t *testing.T) {
	valid := Limit{Code: "ok", Measure: MeasureCount, Period: PeriodDay, Timezone: "UTC", Per: ScopeAccount, Ceiling: 1, OnExceed: EffectDeny}
	change := func(code string, edit func(*Limit)) Limit {
		limit := valid
		limit.Code = code
		edit(&limit)
		return limit
	}
	err := Content{Limits: []Limit{
		valid,
		change("ok", func(*Limit) {}),
		change("no_asset", func(l *Limit) { l.Measure = MeasureAmount }),
		change("bad_zone", func(l *Limit) { l.Timezone = "Brasilia" }),
		change("machine_zone", func(l *Limit) { l.Timezone = "Local" }),
		change("no_scope", func(l *Limit) { l.Per = "" }),
		change("empty_window", func(l *Limit) { l.Window = &Window{From: "06:00", To: "06:00"} }),
		change("count_per_transaction", func(l *Limit) { l.Period, l.Timezone, l.Per = PeriodTransaction, "", "" }),
	}}.Validate()
	var invalid *InvalidContentError
	if !errors.As(err, &invalid) {
		t.Fatalf("err = %v", err)
	}
	fields := make([]string, 0, len(invalid.Problems))
	for _, p := range invalid.Problems {
		fields = append(fields, p.Field)
	}
	want := []string{
		"limits[1].code", "limits[2].asset", "limits[3].timezone", "limits[4].timezone", "limits[5].per", "limits[6].window", "limits[7].measure",
	}
	if !slices.Equal(fields, want) {
		t.Fatalf("fields = %v, want %v", fields, want)
	}
}

func TestEvaluateNeverTurnsSilenceIntoAllow(t *testing.T) {
	content := Content{
		Rules: []Rule{
			{Code: "vip", Expression: `source.group == "vip"`, Effect: EffectAllow},
			{Code: "blocked", Expression: `metadata.status == "blocked"`, Effect: EffectDeny},
		},
		Limits: []Limit{{Code: "per_group", Measure: MeasureCount, Period: PeriodDay, Timezone: "UTC", Per: ScopeGroup, Ceiling: 9, OnExceed: EffectDeny}},
	}
	tests := []struct {
		name string
		in   Input
		want Effect
	}{
		{name: "every field came", in: Input{Source: map[string]string{KeyGroup: "vip"}, Metadata: map[string]string{"status": "ok"}}, want: EffectAllow},
		{name: "a rule reads a missing key", in: Input{Source: map[string]string{KeyGroup: "vip"}}, want: EffectReview},
		{name: "the limit has no subject", in: Input{Metadata: map[string]string{"status": "ok"}}, want: EffectReview},
		{name: "a deny still wins", in: Input{Metadata: map[string]string{"status": "blocked"}}, want: EffectDeny},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.in.At = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
			if got := evaluate(t, content, tt.in); got.Verdict != tt.want {
				t.Fatalf("verdict = %s with %+v, want %s", got.Verdict, got.Findings, tt.want)
			}
		})
	}
}

func TestEvaluateAppliesAssetsAndTheTransactionCeiling(t *testing.T) {
	content := Content{
		Rules: []Rule{{Code: "large", Asset: "BRL", Expression: `amount >= 1000`, Effect: EffectReview}},
		Limits: []Limit{
			{Code: "single", Measure: MeasureAmount, Asset: "BRL", Period: PeriodTransaction, Ceiling: 5000, OnExceed: EffectDeny},
			{Code: "daily", Measure: MeasureAmount, Asset: "BRL", Period: PeriodDay, Timezone: "UTC", Per: ScopeContext, Ceiling: 9000, OnExceed: EffectDeny},
		},
	}
	at := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		asset   string
		amount  int64
		want    Effect
		charges int
	}{
		{asset: "BRL", amount: 999, want: EffectAllow, charges: 1},
		{asset: "BRL", amount: 5000, want: EffectReview, charges: 1},
		{asset: "BRL", amount: 5001, want: EffectDeny, charges: 1},
		{asset: "USD", amount: 5001, want: EffectAllow, charges: 0},
	} {
		got := evaluate(t, content, Input{Asset: tt.asset, Amount: tt.amount, At: at})
		if got.Verdict != tt.want || len(got.Charges) != tt.charges {
			t.Errorf("%d %s = %s with %d charges, want %s with %d", tt.amount, tt.asset, got.Verdict, len(got.Charges), tt.want, tt.charges)
		}
	}
}

func TestCounterSurvivesOnlyANewCeiling(t *testing.T) {
	limit := Limit{Code: "daily", Measure: MeasureCount, Period: PeriodDay, Timezone: "UTC", Per: ScopeAccount, Ceiling: 5, OnExceed: EffectDeny}
	raised := limit
	raised.Ceiling, raised.OnExceed, raised.Description = 10, EffectReview, "raised"
	if raised.buildKey() != limit.buildKey() {
		t.Error("a new ceiling forgot what was already used")
	}
	moved := limit
	moved.Timezone = "America/Sao_Paulo"
	if moved.buildKey() == limit.buildKey() {
		t.Error("another timezone kept counting on days that start at another hour")
	}
}
