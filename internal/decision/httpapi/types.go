package httpapi

import (
	"fmt"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/command"
	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/platform/httpkit"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

type Metadata map[string]string

func (Metadata) Schema(huma.Registry) *huma.Schema {
	entries, valueLength := policyapi.MaxMetadataEntries, policyapi.MaxMetadataValueLength
	return &huma.Schema{
		Type:                 huma.TypeObject,
		Description:          "What your rules need to know about the transaction, such as a risk score. Do not send personal data. The rules read all of it, and only the keys that the policy or its draft read are kept.",
		MaxProperties:        &entries,
		AdditionalProperties: &huma.Schema{Type: huma.TypeString, MaxLength: &valueLength},
	}
}

type Party struct {
	Account *string `json:"account,omitempty" doc:"Your id of the account" minLength:"1" maxLength:"255"`
	Group   *string `json:"group,omitempty" doc:"Your id of a group of accounts, such as a customer" minLength:"1" maxLength:"255"`
}

type Initiator struct {
	ID string `json:"id" doc:"Your id of the person who started the transaction" minLength:"1" maxLength:"255"`
}

type Transaction struct {
	Context     string     `json:"context" doc:"The flow this transaction belongs to. It chooses the policy." pattern:"^[a-z0-9][a-z0-9_.:-]{0,127}$" example:"pix-out"`
	Operation   string     `json:"operation" doc:"Your name for the kind of transaction" pattern:"^[a-z0-9][a-z0-9_.:-]{0,63}$" example:"transfer"`
	Asset       string     `json:"asset" pattern:"^[A-Z][A-Z0-9]{1,15}$" example:"BRL"`
	Amount      string     `json:"amount" doc:"Positive 64-bit integer in the asset's minor unit" pattern:"^[1-9][0-9]*$" example:"15000"`
	Source      *Party     `json:"source,omitempty" doc:"Where the money leaves. Limits per account and per group count it."`
	Destination *Party     `json:"destination,omitempty"`
	Initiator   *Initiator `json:"initiator,omitempty"`
	Metadata    *Metadata  `json:"metadata,omitempty"`
}

type createDecisionRequest struct {
	Transaction
	ExpiresIn int64 `json:"expires_in,omitempty" doc:"Seconds the limits stay reserved without a confirm. Ask for more when the money waits, as in a hold." minimum:"30" maximum:"2678400" default:"900"`
}

type createUnguardedRequest struct {
	Transaction
	OccurredAt time.Time `json:"occurred_at" doc:"When the transaction happened, in the last 31 days. It counts in the limits of that moment." format:"date-time"`
	Reason     string    "json:\"reason\" doc:\"Why nobody asked before. `observed`: you only report, to try a policy. `unavailable`: you went on without an answer. `superseded`: the decision gave way to another request of the same key.\" enum:\"observed,unavailable,superseded\""
}

type confirmDecisionRequest struct {
	Attempt int64   "json:\"attempt\" doc:\"The `attempt` of the answer you acted on\" minimum:\"1\""
	Amount  *string `json:"amount,omitempty" doc:"The real amount, when it is not the decided one. Positive 64-bit integer in the asset's minor unit." pattern:"^[1-9][0-9]*$"`
}

type releaseDecisionRequest struct {
	Attempt int64 "json:\"attempt\" doc:\"The `attempt` of the answer you acted on\" minimum:\"1\""
}

type Finding struct {
	Kind   string `json:"kind" enum:"rule,limit"`
	Code   string `json:"code" doc:"The code of the rule or limit in the policy"`
	Effect string `json:"effect" enum:"allow,review,deny"`
	Reason string "json:\"reason\" doc:\"`inconclusive` is a rule or limit that needed a field the request did not have\" enum:\"matched,exceeded,inconclusive\""
}

type PolicyRef struct {
	ID      ids.UUID `json:"id" format:"uuid"`
	Version int64    `json:"version"`
}

type DecisionAnswer struct {
	ID              ids.UUID   `json:"id" format:"uuid"`
	Attempt         int64      `json:"attempt" doc:"Goes up each time the request is evaluated again. Send it in confirm and release."`
	Outcome         string     "json:\"outcome\" doc:\"The only field to obey. `allow`: go on, then confirm or release. `deny` and `review`: do not go on. `settled`: this transaction was already confirmed. `none`: nothing is reserved anymore, so ask again with the same key.\" enum:\"allow,deny,review,settled,none\""
	Verdict         string     "json:\"verdict\" doc:\"What the policy said. In `advisory` mode it can be `deny` or `review` with `outcome` `allow`.\" enum:\"allow,review,deny\""
	Status          string     `json:"status" enum:"reserved,in_review,denied,confirmed,released,expired"`
	Mode            string     `json:"mode" enum:"off,advisory,enforce"`
	Policy          PolicyRef  `json:"policy"`
	Findings        []Finding  `json:"findings" doc:"The rules that matched and the limits exceeded. Do not show them to who started the transaction."`
	ExpiresAt       *time.Time `json:"expires_at,omitempty" doc:"When the reservation or the review ends"`
	ConfirmedAmount *string    `json:"confirmed_amount,omitempty"`
	Late            bool       `json:"late" doc:"true when the confirm came after the reservation expired"`
	OtherRequest    bool       `json:"other_request,omitempty" doc:"true when this is the answer to another request that came before with the same key, and nothing was decided about the one you sent: use another key. Only a service of Kumi gets it."`
}

type Evaluation struct {
	Outcome  string    `json:"outcome" enum:"allow,review,deny"`
	Verdict  string    `json:"verdict" enum:"allow,review,deny"`
	Mode     string    `json:"mode" enum:"off,advisory,enforce"`
	Policy   PolicyRef `json:"policy"`
	Findings []Finding `json:"findings"`
}

type DecisionRecord struct {
	ID              ids.UUID   `json:"id" format:"uuid"`
	Context         string     `json:"context"`
	Operation       string     `json:"operation"`
	Asset           string     `json:"asset"`
	Amount          string     `json:"amount"`
	Status          string     `json:"status" enum:"reserved,in_review,denied,confirmed,released,expired"`
	Attempt         int64      `json:"attempt"`
	Outcome         string     `json:"outcome" doc:"What the caller was told: after a review, what the person answered" enum:"allow,review,deny"`
	Verdict         string     `json:"verdict" doc:"What the policy said" enum:"allow,review,deny"`
	Mode            string     `json:"mode" enum:"off,advisory,enforce"`
	Policy          PolicyRef  `json:"policy"`
	Findings        []Finding  `json:"findings"`
	ClientID        string     `json:"client_id" doc:"The app that asked"`
	IdempotencyKey  string     `json:"idempotency_key"`
	ConfirmedAmount *string    `json:"confirmed_amount,omitempty"`
	Late            bool       `json:"late"`
	CreatedAt       time.Time  `json:"created_at"`
	DecidedAt       time.Time  `json:"decided_at" doc:"When the current attempt was evaluated"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	SettledAt       *time.Time `json:"settled_at,omitempty" doc:"When it was confirmed, released or expired, or refused by a person"`
	Unguarded       *Unguarded `json:"unguarded,omitempty" doc:"Present when the transaction happened without a decision"`
}

type Unguarded struct {
	OccurredAt time.Time `json:"occurred_at" doc:"When the caller says it happened. Mamori learned of it at the created_at of the decision."`
	Reason     string    `json:"reason" enum:"observed,unavailable,superseded"`
}

type reviewRequest struct {
	Attempt int64  "json:\"attempt\" doc:\"The `attempt` of the decision you read\" minimum:\"1\""
	Reason  string `json:"reason" doc:"Why. It stays with the decision and goes to the audit trail." minLength:"1" maxLength:"500"`
}

type Review struct {
	Resolution string    `json:"resolution" enum:"approved,refused"`
	Reason     string    `json:"reason"`
	ReviewedBy string    `json:"reviewed_by" doc:"Id of the person"`
	ReviewedAt time.Time `json:"reviewed_at"`
}

type ReviewedDecision struct {
	DecisionRecord
	Review Review `json:"review"`
}

type DecisionDetail struct {
	DecisionRecord
	Review  *Review          `json:"review,omitempty" doc:"What a person answered to the current attempt"`
	Request *DecisionRequest `json:"request,omitempty" doc:"What was asked. Absent after its retention, 90 days by default."`
}

type DecisionRequest struct {
	Source      *Party     `json:"source,omitempty"`
	Destination *Party     `json:"destination,omitempty"`
	Initiator   *Initiator `json:"initiator,omitempty"`
	Metadata    *Metadata  `json:"metadata,omitempty" doc:"Only the keys that the policy or its draft read when it was decided"`
	// DroppedMetadata has names, never values.
	DroppedMetadata []string `json:"dropped_metadata,omitempty" doc:"Names of the first 20 keys that were sent, evaluated and not kept"`
}

type DecisionPage struct {
	Data []DecisionRecord `json:"data"`
	Page httpkit.PageInfo `json:"page"`
}

func readTransaction(body Transaction) (domain.Request, error) {
	var problems httpkit.FieldErrors
	out := domain.Request{
		Context: body.Context, Operation: body.Operation, Asset: body.Asset, ExpiresIn: domain.DefaultReservation,
		Source: readParty(&problems, "body.source", body.Source), Destination: readParty(&problems, "body.destination", body.Destination),
	}
	if body.Initiator != nil {
		out.InitiatorID = body.Initiator.ID
		problems.CheckText("body.initiator.id", body.Initiator.ID)
	}
	if body.Metadata != nil {
		out.Metadata = *body.Metadata
		for key, value := range out.Metadata {
			if key == "" || len(key) > policyapi.MaxMetadataKeyLength {
				problems.Add("body.metadata", fmt.Sprintf("a key has 1 to %d bytes", policyapi.MaxMetadataKeyLength))
			}
			problems.CheckText("body.metadata", key, value)
		}
	}
	if err := problems.ToError(); err != nil {
		return domain.Request{}, err
	}
	amount, err := readAmount(body.Amount)
	out.Amount = amount
	return out, err
}

func readParty(problems *httpkit.FieldErrors, field string, party *Party) domain.Party {
	if party == nil {
		return domain.Party{}
	}
	var out domain.Party
	if party.Account != nil {
		out.Account = *party.Account
	}
	if party.Group != nil {
		out.Group = *party.Group
	}
	problems.CheckText(field, out.Account, out.Group)
	return out
}

func readAmount(raw string) (int64, error) {
	amount, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, errs.New(errcodes.AmountOverflow, "the amount does not fit in a 64-bit integer")
	}
	return amount, nil
}

func toAnswer(d domain.Decision, now time.Time) DecisionAnswer {
	return DecisionAnswer{
		ID: d.ID, Attempt: d.Attempt, Outcome: string(d.AnswerAt(now)), Verdict: string(d.Verdict), Status: string(d.Status),
		Mode: string(d.Mode), Policy: PolicyRef{ID: d.PolicyID, Version: d.PolicyVersion}, Findings: toFindings(d.Findings),
		ExpiresAt: toOptionalTimestamp(d.ExpiresAt), ConfirmedAmount: toOptionalAmount(d.ConfirmedAmount), Late: d.Late,
	}
}

func toEvaluation(e command.Evaluation) Evaluation {
	return Evaluation{
		Outcome: string(e.Outcome), Verdict: string(e.Verdict), Mode: string(e.InForce.Mode),
		Policy: PolicyRef{ID: e.InForce.PolicyID, Version: e.InForce.Version}, Findings: toFindings(e.Findings),
	}
}

func toRecord(d domain.Decision) DecisionRecord {
	return DecisionRecord{
		ID: d.ID, Context: d.Context, Operation: d.Operation, Asset: d.Asset, Amount: strconv.FormatInt(d.Amount, 10),
		Status: string(d.Status), Attempt: d.Attempt, Outcome: string(d.Outcome), Verdict: string(d.Verdict), Mode: string(d.Mode),
		Policy: PolicyRef{ID: d.PolicyID, Version: d.PolicyVersion}, Findings: toFindings(d.Findings), ClientID: d.ClientID,
		IdempotencyKey: d.IdempotencyKey, ConfirmedAmount: toOptionalAmount(d.ConfirmedAmount), Late: d.Late,
		CreatedAt: httpkit.ToTimestamp(d.CreatedAt), DecidedAt: httpkit.ToTimestamp(d.DecidedAt),
		ExpiresAt: toOptionalTimestamp(d.ExpiresAt), SettledAt: toOptionalTimestamp(d.SettledAt),
		Unguarded: toUnguarded(d.Unguarded),
	}
}

func toUnguarded(u *domain.Unguarded) *Unguarded {
	if u == nil {
		return nil
	}
	return &Unguarded{OccurredAt: httpkit.ToTimestamp(u.OccurredAt), Reason: string(u.Reason)}
}

func toReview(r domain.Review) Review {
	return Review{Resolution: string(r.Resolution), Reason: r.Reason, ReviewedBy: r.ReviewedBy, ReviewedAt: httpkit.ToTimestamp(r.ReviewedAt)}
}

func toDetail(found domain.Reviewed) DecisionDetail {
	out, request := DecisionDetail{DecisionRecord: toRecord(found.Decision)}, found.Request
	if found.Review != nil {
		review := toReview(*found.Review)
		out.Review = &review
	}
	if request == nil {
		return out
	}
	out.Request = &DecisionRequest{Source: toParty(request.Source), Destination: toParty(request.Destination)}
	if request.InitiatorID != "" {
		out.Request.Initiator = &Initiator{ID: request.InitiatorID}
	}
	if len(request.Metadata) > 0 {
		metadata := Metadata(request.Metadata)
		out.Request.Metadata = &metadata
	}
	if request.Dropped != nil {
		out.Request.DroppedMetadata = request.Dropped.Names
	}
	return out
}

func toParty(p domain.Party) *Party {
	if p == (domain.Party{}) {
		return nil
	}
	return &Party{Account: httpkit.ToOptional(p.Account), Group: httpkit.ToOptional(p.Group)}
}

func toFindings(findings []policyapi.Finding) []Finding {
	out := make([]Finding, 0, len(findings))
	for _, f := range findings {
		out = append(out, Finding{Kind: string(f.Kind), Code: f.Code, Effect: string(f.Effect), Reason: string(f.Reason)})
	}
	return out
}

func toOptionalTimestamp(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	converted := httpkit.ToTimestamp(*t)
	return &converted
}

func toOptionalAmount(amount *int64) *string {
	if amount == nil {
		return nil
	}
	formatted := strconv.FormatInt(*amount, 10)
	return &formatted
}
