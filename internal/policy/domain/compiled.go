package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/google/cel-go/cel"
)

// Input is what a rule can read. A key the caller did not send is absent from its map, never empty.
type Input struct {
	Context     string
	Operation   string
	Asset       string
	Amount      int64
	Source      map[string]string
	Destination map[string]string
	Initiator   map[string]string
	Metadata    map[string]string
	// Dropped is the metadata that came and was not kept. Only a request read back has it.
	Dropped *Dropped
	At      time.Time
}

type FindingKind string

const (
	FindingRule  FindingKind = "rule"
	FindingLimit FindingKind = "limit"
)

type Reason string

const (
	ReasonMatched      Reason = "matched"
	ReasonInconclusive Reason = "inconclusive"
	ReasonExceeded     Reason = "exceeded"
)

type Finding struct {
	Kind   FindingKind `json:"kind"`
	Code   string      `json:"code"`
	Effect Effect      `json:"effect"`
	Reason Reason      `json:"reason"`
}

// Charge is what a transaction adds to one counter. Key names the counter across versions of the policy: raising a
// ceiling keeps what was used, and changing what the limit measures starts from zero.
type Charge struct {
	Code     string
	Key      string
	Subject  string
	Period   time.Time
	Measure  Measure
	Value    int64
	Ceiling  int64
	OnExceed Effect
}

func (c Charge) Exceed() Finding {
	return Finding{Kind: FindingLimit, Code: c.Code, Effect: c.OnExceed, Reason: ReasonExceeded}
}

// Assessment is what the policy says before any counter is read.
type Assessment struct {
	Verdict  Effect
	Findings []Finding
	Charges  []Charge
	// ReviewWindow is how long a person has to answer when the outcome is review.
	ReviewWindow time.Duration
}

func (a *Assessment) Add(finding Finding) {
	a.Findings = append(a.Findings, finding)
	a.Verdict = PickWorst(a.Verdict, finding.Effect)
}

type compiledRule struct {
	Rule
	program cel.Program
	reads   MetadataReads
}

type compiledLimit struct {
	Limit
	key   string
	clock *clock
}

// Compiled is a policy version ready to evaluate. It is immutable and safe to share between requests.
type Compiled struct {
	rules        []compiledRule
	limits       []compiledLimit
	reviewWindow time.Duration
}

func (c Content) Compile() (*Compiled, error) {
	out := &Compiled{rules: make([]compiledRule, 0, len(c.Rules)), limits: make([]compiledLimit, 0, len(c.Limits)), reviewWindow: c.ReadReviewWindow()}
	for _, rule := range c.Rules {
		program, reads, err := buildProgram(rule.Expression)
		if err != nil {
			return nil, fmt.Errorf("compile rule %s: %w", rule.Code, err)
		}
		out.rules = append(out.rules, compiledRule{Rule: rule, program: program, reads: reads})
	}
	for _, limit := range c.Limits {
		compiled, err := limit.compile()
		if err != nil {
			return nil, fmt.Errorf("compile limit %s: %w", limit.Code, err)
		}
		out.limits = append(out.limits, compiled)
	}
	return out, nil
}

func (l Limit) compile() (compiledLimit, error) {
	out := compiledLimit{Limit: l, key: l.buildKey()}
	if l.Period == PeriodTransaction && l.Window == nil {
		return out, nil
	}
	zone, err := loadZone(l.Timezone)
	if err != nil {
		return compiledLimit{}, err
	}
	out.clock = &clock{zone: zone}
	if l.Window != nil {
		window, err := parseWindow(*l.Window)
		if err != nil {
			return compiledLimit{}, err
		}
		out.clock.window = &window
	}
	return out, nil
}

func (l Limit) buildKey() string {
	meaning := []string{string(l.Measure), l.Asset, string(l.Period), l.Timezone, string(l.Per)}
	if l.Window != nil {
		meaning = append(meaning, l.Window.From, l.Window.To)
	}
	sum := sha256.Sum256([]byte(strings.Join(meaning, "|")))
	return l.Code + ":" + hex.EncodeToString(sum[:8])
}

// Evaluate runs every rule and measures every limit. A rule that fails, as one that reads a field that did not come, is
// inconclusive and asks for review: silence never becomes an allow.
func (c *Compiled) Evaluate(in Input) Assessment {
	out := Assessment{Verdict: EffectAllow, Findings: []Finding{}, ReviewWindow: c.reviewWindow}
	vars := map[string]any{
		varAmount: in.Amount, varAsset: in.Asset, varOperation: in.Operation, varContext: in.Context, varTime: in.At,
		varSource: in.Source, varDestination: in.Destination, varInitiator: in.Initiator, varMetadata: in.Metadata,
	}
	for _, rule := range c.rules {
		if rule.Asset != "" && rule.Asset != in.Asset {
			continue
		}
		result, _, err := rule.program.Eval(vars)
		if err != nil {
			out.Add(Finding{Kind: FindingRule, Code: rule.Code, Effect: EffectReview, Reason: ReasonInconclusive})
			continue
		}
		if matched, ok := result.Value().(bool); ok && matched {
			out.Add(Finding{Kind: FindingRule, Code: rule.Code, Effect: rule.Effect, Reason: ReasonMatched})
		}
	}
	for _, limit := range c.limits {
		limit.measure(in, &out)
	}
	return out
}

func (l compiledLimit) measure(in Input, out *Assessment) {
	if l.Asset != "" && l.Asset != in.Asset {
		return
	}
	var day time.Time
	if l.clock != nil {
		var counted bool
		if day, counted = l.clock.readDay(in.At); !counted {
			return
		}
	}
	charge := Charge{Code: l.Code, Key: l.key, Measure: l.Measure, Value: 1, Ceiling: l.Ceiling, OnExceed: l.OnExceed}
	if l.Measure == MeasureAmount {
		charge.Value = in.Amount
	}
	if l.Period == PeriodTransaction {
		if charge.Value > charge.Ceiling {
			out.Add(charge.Exceed())
		}
		return
	}
	subject, ok := l.readSubject(in)
	if !ok {
		out.Add(Finding{Kind: FindingLimit, Code: l.Code, Effect: EffectReview, Reason: ReasonInconclusive})
		return
	}
	charge.Subject = subject
	charge.Period = startPeriod(l.Period, day)
	out.Charges = append(out.Charges, charge)
}

func (l compiledLimit) readSubject(in Input) (string, bool) {
	switch l.Per {
	case ScopeAccount:
		subject, ok := in.Source[KeyAccount]
		return subject, ok
	case ScopeGroup:
		subject, ok := in.Source[KeyGroup]
		return subject, ok
	default:
		return "", true
	}
}
