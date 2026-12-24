package httpapi

import (
	"fmt"
	"strconv"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
	"github.com/kumi-blocks/mamori/internal/policy/domain"
)

type RuleBody struct {
	Code        string  `json:"code" doc:"Unique in the policy, among rules and limits. Answers name the rule by it." pattern:"^[a-z][a-z0-9_.-]{0,63}$"`
	Description *string `json:"description,omitempty" maxLength:"500"`
	Asset       *string "json:\"asset,omitempty\" doc:\"Runs the rule only for this asset. Required when the expression reads `amount`.\" pattern:\"^[A-Z][A-Z0-9]{1,15}$\""
	Expression  string  "json:\"expression\" doc:\"CEL that answers true when the rule applies. It reads `amount`, `asset`, `operation`, `context`, `time`, `source.account`, `source.group`, `destination.account`, `destination.group`, `initiator.id` and `metadata`.\" minLength:\"1\" maxLength:\"2000\""
	Effect      string  `json:"effect" enum:"allow,review,deny"`
}

type WindowBody struct {
	From string `json:"from" doc:"First minute that counts" pattern:"^([01][0-9]|2[0-3]):[0-5][0-9]$" example:"20:00"`
	To   string "json:\"to\" doc:\"First minute that no longer counts. Before `from`, the window crosses midnight.\" pattern:\"^([01][0-9]|2[0-3]):[0-5][0-9]$\" example:\"06:00\""
}

type LimitBody struct {
	Code        string      `json:"code" doc:"Unique in the policy, among rules and limits. A new code starts counting from zero." pattern:"^[a-z][a-z0-9_.-]{0,63}$"`
	Description *string     `json:"description,omitempty" maxLength:"500"`
	Measure     string      "json:\"measure\" doc:\"`amount` adds the amounts, `count` adds 1 per transaction\" enum:\"amount,count\""
	Asset       *string     "json:\"asset,omitempty\" doc:\"Counts only this asset. Required when `measure` is `amount`.\" pattern:\"^[A-Z][A-Z0-9]{1,15}$\""
	Period      string      `json:"period" doc:"A week starts on Monday, a month on the 1st" enum:"transaction,day,week,month"`
	Timezone    *string     "json:\"timezone,omitempty\" doc:\"IANA timezone of the period and of the window. Absent only when `period` is `transaction` and there is no window.\" maxLength:\"64\" example:\"America/Sao_Paulo\""
	Window      *WindowBody `json:"window,omitempty" doc:"Counts, and limits, only the transactions of these hours"`
	Per         *string     "json:\"per,omitempty\" doc:\"Who the limit is for: each source account, each source group or the whole context. Absent when `period` is `transaction`.\" enum:\"account,group,context\""
	Ceiling     string      "json:\"ceiling\" doc:\"The most the period accepts: a 64-bit integer in the asset's minor unit, or a number of transactions\" pattern:\"^(0|[1-9][0-9]*)$\""
	OnExceed    string      `json:"on_exceed" enum:"review,deny"`
}

type createPolicyRequest struct {
	Name            string      `json:"name" doc:"Unique in the tenant. It does not change." minLength:"1" maxLength:"255"`
	Rules           []RuleBody  `json:"rules" maxItems:"100"`
	Limits          []LimitBody `json:"limits" maxItems:"50"`
	ReviewExpiresIn int64       "json:\"review_expires_in,omitempty\" doc:\"Seconds a person has to answer a `review`. After that it expires, and the transaction does not go on.\" minimum:\"300\" maximum:\"2678400\" default:\"86400\""
}

type updateDraftRequest struct {
	Revision        int64       "json:\"revision\" doc:\"The `revision` of the draft you read\" minimum:\"1\""
	Rules           []RuleBody  `json:"rules" maxItems:"100"`
	Limits          []LimitBody `json:"limits" maxItems:"50"`
	ReviewExpiresIn int64       "json:\"review_expires_in,omitempty\" doc:\"Seconds a person has to answer a `review`. After that it expires, and the transaction does not go on.\" minimum:\"300\" maximum:\"2678400\" default:\"86400\""
}

type publishPolicyRequest struct {
	Revision int64 "json:\"revision\" doc:\"The `revision` of the draft to publish\" minimum:\"1\""
}

type revertPolicyRequest struct {
	Version          int64 `json:"version" doc:"The version to publish again" minimum:"1"`
	PublishedVersion int64 "json:\"published_version\" doc:\"The `published_version` you read, which this call replaces\" minimum:\"1\""
}

type bindContextRequest struct {
	PolicyID ids.UUID `json:"policy_id" format:"uuid"`
	Mode     string   "json:\"mode\" doc:\"`enforce` blocks, `advisory` always answers `allow` and shows the verdict, `off` evaluates and counts nothing\" enum:\"off,advisory,enforce\""
	Revision int64    "json:\"revision\" doc:\"The `revision` of the context you read, or 0 for a new one\" minimum:\"0\""
}

type PolicySummary struct {
	ID               ids.UUID  `json:"id" format:"uuid"`
	Name             string    `json:"name"`
	Revision         int64     `json:"revision" doc:"Goes up on each change of the draft"`
	PublishedVersion *int64    `json:"published_version,omitempty" doc:"The version in force. Absent when the policy was never published."`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type Policy struct {
	PolicySummary
	Rules           []RuleBody   `json:"rules" doc:"Rules of the draft"`
	Limits          []LimitBody  `json:"limits" doc:"Limits of the draft"`
	ReviewExpiresIn int64        "json:\"review_expires_in\" doc:\"Seconds a person has to answer a `review`\""
	KeptMetadata    KeptMetadata `json:"kept_metadata"`
}

// KeptMetadata is what stays with each decision of the policy.
type KeptMetadata struct {
	All  bool     `json:"all" doc:"A rule goes through the whole metadata, so every key is kept"`
	Keys []string `json:"keys" doc:"The keys that the version in force or the draft read. The others are evaluated and not kept."`
}

type PolicyVersionSummary struct {
	Version      int64     `json:"version"`
	RevertedFrom *int64    `json:"reverted_from,omitempty" doc:"The earlier version this one repeats"`
	PublishedBy  string    `json:"published_by" doc:"Id of who published it"`
	PublishedAt  time.Time `json:"published_at"`
}

type PolicyVersion struct {
	PolicyVersionSummary
	PolicyID        ids.UUID    `json:"policy_id" format:"uuid"`
	Rules           []RuleBody  `json:"rules"`
	Limits          []LimitBody `json:"limits"`
	ReviewExpiresIn int64       "json:\"review_expires_in\" doc:\"Seconds a person has to answer a `review`\""
}

type Context struct {
	Context   string    `json:"context"`
	PolicyID  ids.UUID  `json:"policy_id" format:"uuid"`
	Mode      string    `json:"mode" enum:"off,advisory,enforce"`
	Revision  int64     `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

type PolicyPage struct {
	Data []PolicySummary  `json:"data"`
	Page httpkit.PageInfo `json:"page"`
}

type PolicyVersionPage struct {
	Data []PolicyVersionSummary `json:"data"`
	Page httpkit.PageInfo       `json:"page"`
}

type ContextPage struct {
	Data []Context        `json:"data"`
	Page httpkit.PageInfo `json:"page"`
}

func readContent(rules []RuleBody, limits []LimitBody, reviewExpiresIn int64) (domain.Content, error) {
	var problems httpkit.FieldErrors
	out := domain.Content{Rules: make([]domain.Rule, 0, len(rules)), Limits: make([]domain.Limit, 0, len(limits)), ReviewWindow: time.Duration(reviewExpiresIn) * time.Second}
	for i, r := range rules {
		problems.CheckText(fmt.Sprintf("body.rules[%d]", i), readOptional(r.Description), r.Expression)
		out.Rules = append(out.Rules, domain.Rule{
			Code: r.Code, Description: readOptional(r.Description), Asset: readOptional(r.Asset), Expression: r.Expression,
			Effect: domain.Effect(r.Effect),
		})
	}
	for i, l := range limits {
		problems.CheckText(fmt.Sprintf("body.limits[%d]", i), readOptional(l.Description), readOptional(l.Timezone))
		ceiling, err := strconv.ParseInt(l.Ceiling, 10, 64)
		if err != nil {
			problems.Add(fmt.Sprintf("body.limits[%d].ceiling", i), "must fit in a 64-bit integer")
		}
		limit := domain.Limit{
			Code: l.Code, Description: readOptional(l.Description), Measure: domain.Measure(l.Measure), Asset: readOptional(l.Asset),
			Period: domain.PeriodKind(l.Period), Timezone: readOptional(l.Timezone), Per: domain.Scope(readOptional(l.Per)),
			Ceiling: ceiling, OnExceed: domain.Effect(l.OnExceed),
		}
		if l.Window != nil {
			limit.Window = &domain.Window{From: l.Window.From, To: l.Window.To}
		}
		out.Limits = append(out.Limits, limit)
	}
	return out, problems.ToError()
}

func readOptional(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func toContent(content domain.Content) ([]RuleBody, []LimitBody) {
	rules := make([]RuleBody, 0, len(content.Rules))
	for _, r := range content.Rules {
		rules = append(rules, RuleBody{
			Code: r.Code, Description: httpkit.ToOptional(r.Description), Asset: httpkit.ToOptional(r.Asset),
			Expression: r.Expression, Effect: string(r.Effect),
		})
	}
	limits := make([]LimitBody, 0, len(content.Limits))
	for _, l := range content.Limits {
		body := LimitBody{
			Code: l.Code, Description: httpkit.ToOptional(l.Description), Measure: string(l.Measure), Asset: httpkit.ToOptional(l.Asset),
			Period: string(l.Period), Timezone: httpkit.ToOptional(l.Timezone), Per: httpkit.ToOptional(string(l.Per)),
			Ceiling: strconv.FormatInt(l.Ceiling, 10), OnExceed: string(l.OnExceed),
		}
		if l.Window != nil {
			body.Window = &WindowBody{From: l.Window.From, To: l.Window.To}
		}
		limits = append(limits, body)
	}
	return rules, limits
}

func toPolicy(p domain.Policy) Policy {
	rules, limits := toContent(p.Draft)
	kept := p.ReadKeptMetadata()
	return Policy{
		PolicySummary: toPolicySummary(domain.PolicySummary{
			ID: p.ID, Name: p.Name, Revision: p.Revision, Version: p.Version, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
		}),
		Rules: rules, Limits: limits, ReviewExpiresIn: toSeconds(p.Draft.ReadReviewWindow()),
		KeptMetadata: KeptMetadata{All: kept.All, Keys: append([]string{}, kept.Keys...)},
	}
}

func toSeconds(d time.Duration) int64 { return int64(d / time.Second) }

func toPolicySummary(p domain.PolicySummary) PolicySummary {
	return PolicySummary{
		ID: p.ID, Name: p.Name, Revision: p.Revision, PublishedVersion: httpkit.ToOptional(p.Version),
		CreatedAt: httpkit.ToTimestamp(p.CreatedAt), UpdatedAt: httpkit.ToTimestamp(p.UpdatedAt),
	}
}

func toVersion(v domain.Version) PolicyVersion {
	rules, limits := toContent(v.Content)
	return PolicyVersion{
		PolicyVersionSummary: toVersionSummary(domain.VersionSummary{
			Number: v.Number, RevertedFrom: v.RevertedFrom, PublishedBy: v.PublishedBy, PublishedAt: v.PublishedAt,
		}),
		PolicyID: v.PolicyID, Rules: rules, Limits: limits, ReviewExpiresIn: toSeconds(v.Content.ReadReviewWindow()),
	}
}

func toVersionSummary(v domain.VersionSummary) PolicyVersionSummary {
	return PolicyVersionSummary{
		Version: v.Number, RevertedFrom: httpkit.ToOptional(v.RevertedFrom), PublishedBy: v.PublishedBy,
		PublishedAt: httpkit.ToTimestamp(v.PublishedAt),
	}
}

func toContext(b domain.Binding) Context {
	return Context{
		Context: b.Context, PolicyID: b.PolicyID, Mode: string(b.Mode), Revision: b.Revision, UpdatedAt: httpkit.ToTimestamp(b.UpdatedAt),
	}
}

func toItems[T, B any](items []T, convert func(T) B) []B {
	out := make([]B, 0, len(items))
	for _, item := range items {
		out = append(out, convert(item))
	}
	return out
}
