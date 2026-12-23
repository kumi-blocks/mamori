package domain

import (
	"fmt"
	"strings"
	"time"
)

// Effect is what a rule or a limit asks for. The most severe one wins.
type Effect string

const (
	EffectAllow  Effect = "allow"
	EffectReview Effect = "review"
	EffectDeny   Effect = "deny"
)

func (e Effect) severity() int {
	switch e {
	case EffectDeny:
		return 2
	case EffectReview:
		return 1
	default:
		return 0
	}
}

// PickWorst is the most severe of a and b.
func PickWorst(a, b Effect) Effect {
	if b.severity() > a.severity() {
		return b
	}
	return a
}

type Measure string

const (
	MeasureAmount Measure = "amount"
	MeasureCount  Measure = "count"
)

type PeriodKind string

const (
	PeriodTransaction PeriodKind = "transaction"
	PeriodDay         PeriodKind = "day"
	PeriodWeek        PeriodKind = "week"
	PeriodMonth       PeriodKind = "month"
)

type Scope string

const (
	ScopeAccount Scope = "account"
	ScopeGroup   Scope = "group"
	ScopeContext Scope = "context"
)

// Content is what a policy decides with. A published version never changes it.
type Content struct {
	Rules  []Rule  `json:"rules"`
	Limits []Limit `json:"limits"`
	// ReviewWindow is how long a review waits for a person before it expires. Zero is DefaultReviewWindow.
	ReviewWindow time.Duration `json:"review_window,omitempty"`
}

const DefaultReviewWindow = 24 * time.Hour

func (c Content) ReadReviewWindow() time.Duration {
	if c.ReviewWindow == 0 {
		return DefaultReviewWindow
	}
	return c.ReviewWindow
}

// ReadLongestPeriod is an upper bound of how far back the counters of the limits go. Zero is a policy that adds up nothing.
func (c Content) ReadLongestPeriod() time.Duration {
	const day = 24 * time.Hour
	lengths := map[PeriodKind]time.Duration{PeriodDay: 2 * day, PeriodWeek: 8 * day, PeriodMonth: 32 * day}
	var longest time.Duration
	for _, limit := range c.Limits {
		longest = max(longest, lengths[limit.Period])
	}
	return longest
}

// Rule applies to every asset, or to Asset alone. A rule that reads the amount must name its asset: 1000 means nothing
// without one.
type Rule struct {
	Code        string `json:"code"`
	Description string `json:"description,omitempty"`
	Asset       string `json:"asset,omitempty"`
	Expression  string `json:"expression"`
	Effect      Effect `json:"effect"`
}

// Window is the hours of the day a limit counts, in the limit's timezone. To before From crosses midnight.
type Window struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type Limit struct {
	Code        string     `json:"code"`
	Description string     `json:"description,omitempty"`
	Measure     Measure    `json:"measure"`
	Asset       string     `json:"asset,omitempty"`
	Period      PeriodKind `json:"period"`
	Timezone    string     `json:"timezone,omitempty"`
	Window      *Window    `json:"window,omitempty"`
	Per         Scope      `json:"per,omitempty"`
	Ceiling     int64      `json:"ceiling"`
	OnExceed    Effect     `json:"on_exceed"`
}

type Problem struct {
	Field   string
	Message string
}

// InvalidContentError lists everything wrong with a draft, each problem named by where it is.
type InvalidContentError struct {
	Problems []Problem
}

func (e *InvalidContentError) Error() string {
	messages := make([]string, 0, len(e.Problems))
	for _, p := range e.Problems {
		messages = append(messages, p.Field+": "+p.Message)
	}
	return "invalid policy content: " + strings.Join(messages, "; ")
}

type problems []Problem

func (p *problems) add(field, format string, args ...any) {
	*p = append(*p, Problem{Field: field, Message: fmt.Sprintf(format, args...)})
}

// Validate refuses what would fail or surprise at decision time: a rule that does not compile, may cost too much or
// reads an unknown field, and a limit that measures nothing.
func (c Content) Validate() error {
	var found problems
	seen := map[string]bool{}
	for i, rule := range c.Rules {
		field := fmt.Sprintf("rules[%d]", i)
		if seen[rule.Code] {
			found.add(field+".code", "%q is used twice", rule.Code)
		}
		seen[rule.Code] = true
		if message := checkExpression(rule); message != "" {
			found.add(field+".expression", "%s", message)
		}
	}
	for i, limit := range c.Limits {
		field := fmt.Sprintf("limits[%d]", i)
		if seen[limit.Code] {
			found.add(field+".code", "%q is used twice", limit.Code)
		}
		seen[limit.Code] = true
		limit.validate(field, &found)
	}
	if len(found) > 0 {
		return &InvalidContentError{Problems: found}
	}
	return nil
}

func (l Limit) validate(field string, found *problems) {
	if l.Measure == MeasureAmount && l.Asset == "" {
		found.add(field+".asset", "a limit by amount must name its asset")
	}
	if l.OnExceed != EffectDeny && l.OnExceed != EffectReview {
		found.add(field+".on_exceed", "must be deny or review")
	}
	if l.Period == PeriodTransaction {
		if l.Measure != MeasureAmount {
			found.add(field+".measure", "a limit per transaction measures the amount")
		}
		if l.Per != "" {
			found.add(field+".per", "a limit per transaction counts nothing per account, group or context")
		}
	} else if l.Per == "" {
		found.add(field+".per", "must be account, group or context")
	}
	l.validateClock(field, found)
}

func (l Limit) validateClock(field string, found *problems) {
	if l.Period == PeriodTransaction && l.Window == nil {
		if l.Timezone != "" {
			found.add(field+".timezone", "a limit per transaction without a window reads no clock")
		}
		return
	}
	if _, err := loadZone(l.Timezone); err != nil {
		found.add(field+".timezone", "must be an IANA timezone, such as America/Sao_Paulo")
	}
	if l.Window == nil {
		return
	}
	if _, err := parseWindow(*l.Window); err != nil {
		found.add(field+".window", "%s", err)
	}
}

func loadZone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("%q is not an IANA timezone", name)
	}
	return time.LoadLocation(name)
}
