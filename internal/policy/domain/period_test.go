package domain

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestPeriodsStartOnTheLocalCalendar(t *testing.T) {
	// America/Sao_Paulo is UTC-3. Its last DST started on 2018-11-04, when 00:00 did not exist, and ended on 2018-02-18,
	// when 23:00 to 24:00 of the 17th happened twice.
	night := &Window{From: "20:00", To: "06:00"}
	tests := []struct {
		name    string
		at      string
		period  PeriodKind
		window  *Window
		want    string
		skipped bool
	}{
		{name: "before local midnight is still the day before in UTC", at: "2026-03-11T02:59:59Z", period: PeriodDay, want: "2026-03-10"},
		{name: "local midnight opens the day", at: "2026-03-11T03:00:00Z", period: PeriodDay, want: "2026-03-11"},
		{name: "the last instant before the skipped hour", at: "2018-11-04T02:59:59Z", period: PeriodDay, want: "2018-11-03"},
		{name: "a day that starts at 01:00", at: "2018-11-04T03:00:00Z", period: PeriodDay, want: "2018-11-04"},
		{name: "the repeated hour is the same day the first time", at: "2018-02-18T01:30:00Z", period: PeriodDay, want: "2018-02-17"},
		{name: "the repeated hour is the same day the second time", at: "2018-02-18T02:30:00Z", period: PeriodDay, want: "2018-02-17"},
		{name: "a week starts on Monday", at: "2026-03-15T12:00:00Z", period: PeriodWeek, want: "2026-03-09"},
		{name: "a Monday starts its week", at: "2026-03-16T12:00:00Z", period: PeriodWeek, want: "2026-03-16"},
		{name: "the 1st in UTC is still the month before", at: "2026-03-01T01:00:00Z", period: PeriodMonth, want: "2026-02-01"},
		{name: "the evening opens the night", at: "2026-03-10T23:30:00Z", period: PeriodDay, window: night, want: "2026-03-10"},
		{name: "the early hours belong to the night before", at: "2026-03-11T08:59:00Z", period: PeriodDay, window: night, want: "2026-03-10"},
		{name: "the end of the window does not count", at: "2026-03-11T09:00:00Z", period: PeriodDay, window: night, skipped: true},
		{name: "a night that opens on the last day of the month stays in it", at: "2026-04-01T05:00:00Z", period: PeriodMonth, window: night, want: "2026-03-01"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tt.at)
			if err != nil {
				t.Fatal(err)
			}
			limit := Limit{
				Code: "l", Measure: MeasureCount, Period: tt.period, Timezone: "America/Sao_Paulo", Window: tt.window,
				Per: ScopeContext, Ceiling: 1, OnExceed: EffectDeny,
			}
			charges := evaluate(t, Content{Limits: []Limit{limit}}, Input{At: at}).Charges
			if tt.skipped {
				if len(charges) != 0 {
					t.Fatalf("charges = %+v, want none", charges)
				}
				return
			}
			if len(charges) != 1 || charges[0].Period.Format(time.DateOnly) != tt.want {
				t.Fatalf("charges = %+v, want one on %s", charges, tt.want)
			}
		})
	}
}

func evaluate(t *testing.T, content Content, in Input) Assessment {
	t.Helper()
	if err := content.Validate(); err != nil {
		t.Fatal(err)
	}
	compiled, err := content.Compile()
	if err != nil {
		t.Fatal(err)
	}
	return compiled.Evaluate(in)
}
