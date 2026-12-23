package postgres

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/platform/events"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

const (
	aggregateDecision = "decision"
	aggregateReview   = "review"
)

// outcomeEvent never has the accounts, the initiator or the metadata of the request.
type outcomeEvent struct {
	DecisionID    string         `json:"decision_id"`
	Attempt       string         `json:"attempt"`
	Context       string         `json:"context"`
	Operation     string         `json:"operation"`
	Asset         string         `json:"asset"`
	Amount        string         `json:"amount"`
	Outcome       string         `json:"outcome"`
	PolicyID      string         `json:"policy_id"`
	PolicyVersion string         `json:"policy_version"`
	Findings      []eventFinding `json:"findings"`
	DecidedAt     time.Time      `json:"decided_at"`
	ExpiresAt     *time.Time     `json:"expires_at,omitempty"`
}

type eventFinding struct {
	Kind   string `json:"kind"`
	Code   string `json:"code"`
	Effect string `json:"effect"`
	Reason string `json:"reason"`
}

func (s *Store) RecordOutcome(ctx context.Context, d domain.Decision) error {
	verb := "review_opened"
	if d.Outcome == policyapi.EffectDeny {
		verb = "denied"
	}
	return s.Write(ctx, "record_outcome", func(ctx context.Context, tx pgx.Tx) error {
		err := events.Write(ctx, tx, events.Fact{
			Aggregate: aggregateDecision, ID: d.ID, Version: d.Attempt, Verb: verb, Payload: toOutcomeEvent(d),
		})
		if err != nil || d.Outcome != policyapi.EffectDeny {
			return err
		}
		return events.WriteAudit(ctx, tx, events.AuditRecord{
			Action: "decision.deny", TargetType: aggregateDecision, TargetID: d.ID.String(), Version: d.Attempt, OccurredAt: d.DecidedAt,
			Details: map[string]any{
				"context": d.Context, "policy_id": d.PolicyID.String(), "policy_version": d.PolicyVersion, "denied_by": listDenials(d.Findings),
			},
		})
	})
}

func toOutcomeEvent(d domain.Decision) outcomeEvent {
	event := outcomeEvent{
		DecisionID: d.ID.String(), Attempt: strconv.FormatInt(d.Attempt, 10), Context: d.Context, Operation: d.Operation, Asset: d.Asset,
		Amount: strconv.FormatInt(d.Amount, 10), Outcome: string(d.Outcome), PolicyID: d.PolicyID.String(),
		PolicyVersion: strconv.FormatInt(d.PolicyVersion, 10), Findings: make([]eventFinding, 0, len(d.Findings)),
		DecidedAt: d.DecidedAt, ExpiresAt: d.ExpiresAt,
	}
	for _, f := range d.Findings {
		event.Findings = append(event.Findings, eventFinding{
			Kind: string(f.Kind), Code: f.Code, Effect: string(f.Effect), Reason: string(f.Reason),
		})
	}
	return event
}

func listDenials(findings []policyapi.Finding) []string {
	var codes []string
	for _, f := range findings {
		if f.Effect == policyapi.EffectDeny {
			codes = append(codes, f.Code)
		}
	}
	return codes
}

// reviewEvent never has the reason, which a person wrote, nor who answered.
type reviewEvent struct {
	DecisionID string    `json:"decision_id"`
	Attempt    string    `json:"attempt"`
	Context    string    `json:"context"`
	Operation  string    `json:"operation"`
	Asset      string    `json:"asset"`
	Amount     string    `json:"amount"`
	ResolvedAt time.Time `json:"resolved_at"`
	// ExpiresAt is until when an approval holds the limits.
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

func (s *Store) RecordReview(ctx context.Context, d domain.Decision, review *domain.Review) error {
	event := reviewEvent{
		DecisionID: d.ID.String(), Attempt: strconv.FormatInt(d.Attempt, 10), Context: d.Context, Operation: d.Operation, Asset: d.Asset,
		Amount: strconv.FormatInt(d.Amount, 10),
	}
	verb := "expired"
	if review != nil {
		verb, event.ResolvedAt, event.ExpiresAt = string(review.Resolution), review.ReviewedAt, d.ExpiresAt
	} else {
		event.ResolvedAt = *d.SettledAt
	}
	return s.Write(ctx, "record_review", func(ctx context.Context, tx pgx.Tx) error {
		err := events.Write(ctx, tx, events.Fact{Aggregate: aggregateReview, ID: d.ID, Version: d.Attempt, Verb: verb, Payload: event})
		if err != nil || review == nil {
			return err
		}
		return events.WriteAudit(ctx, tx, events.AuditRecord{
			Action: "review." + verb, TargetType: aggregateDecision, TargetID: d.ID.String(), Version: d.Attempt, Reason: review.Reason,
			OccurredAt: review.ReviewedAt,
			Details:    map[string]any{"context": d.Context, "policy_id": d.PolicyID.String(), "policy_version": d.PolicyVersion},
		})
	})
}
