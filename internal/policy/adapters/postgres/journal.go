package postgres

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/kumi-blocks/mamori/internal/platform/events"
	"github.com/kumi-blocks/mamori/internal/policy/domain"
)

type publishedEvent struct {
	PolicyID     string    `json:"policy_id"`
	Name         string    `json:"name"`
	Version      string    `json:"version"`
	RevertedFrom string    `json:"reverted_from,omitempty"`
	PublishedAt  time.Time `json:"published_at"`
}

func (s *Store) RecordPublished(ctx context.Context, p domain.Policy, v domain.Version) error {
	payload := publishedEvent{
		PolicyID: p.ID.String(), Name: p.Name, Version: strconv.FormatInt(v.Number, 10), PublishedAt: v.PublishedAt,
	}
	audit := events.AuditRecord{
		Action: "policy.publish", TargetType: "policy", TargetID: p.ID.String(), Version: v.Number, OccurredAt: v.PublishedAt,
		Details: map[string]any{"rules": len(v.Content.Rules), "limits": len(v.Content.Limits)},
	}
	if v.RevertedFrom > 0 {
		payload.RevertedFrom = strconv.FormatInt(v.RevertedFrom, 10)
		audit.Action = "policy.revert"
		audit.Details["reverted_from"] = v.RevertedFrom
	}
	return s.Write(ctx, "record_published", func(ctx context.Context, tx pgx.Tx) error {
		err := events.Write(ctx, tx, events.Fact{Aggregate: "policy", ID: p.ID, Version: v.Number, Verb: "published", Payload: payload})
		if err != nil {
			return err
		}
		return events.WriteAudit(ctx, tx, audit)
	})
}

func (s *Store) RecordBinding(ctx context.Context, before, after domain.Binding) error {
	details := map[string]any{"policy_id": after.PolicyID.String(), "mode": string(after.Mode)}
	if before.Revision > 0 {
		details["previous_policy_id"] = before.PolicyID.String()
		details["previous_mode"] = string(before.Mode)
	}
	return s.Write(ctx, "record_binding", func(ctx context.Context, tx pgx.Tx) error {
		return events.WriteAudit(ctx, tx, events.AuditRecord{
			Action: "context.change", TargetType: "context", TargetID: after.Context, Version: after.Revision,
			Details: details, OccurredAt: after.UpdatedAt,
		})
	})
}
