package events

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-auth/go/auth"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-events/go/auditfact"
	"github.com/kumi-blocks/libs/kumi-events/go/cloudevent"
	"github.com/kumi-blocks/libs/kumi-store/go/outbox"
	"github.com/kumi-blocks/libs/kumi-tenancy/go/tenancy"
)

const product = "mamori"

// Fact is one fact of an aggregate: mamori.<aggregate>.<verb>.v1 on mamori.<aggregate>.v1 (ADR 08).
type Fact struct {
	Aggregate string
	ID        ids.UUID
	Version   int64
	Verb      string
	Payload   any
}

// AuditRecord is who did what, for the audit trail. Details never has what the caller sent about a transaction.
type AuditRecord struct {
	Action     string
	TargetType string
	TargetID   string
	Version    int64
	Reason     string
	Details    map[string]any
	OccurredAt time.Time
}

// Write puts the fact in the outbox of tx, the transaction that made it true.
func Write(ctx context.Context, tx pgx.Tx, fact Fact) error {
	payload, err := json.Marshal(fact.Payload)
	if err != nil {
		return fmt.Errorf("events: encode %s payload: %w", fact.Aggregate, err)
	}
	headers, err := buildHeaders(ctx)
	if err != nil {
		return err
	}
	return outbox.Write(ctx, tx, outbox.Message{
		AggregateType:    fact.Aggregate,
		AggregateID:      fact.ID.String(),
		AggregateVersion: fact.Version,
		EventType:        product + "." + fact.Aggregate + "." + fact.Verb + ".v1",
		Topic:            product + "." + fact.Aggregate + ".v1",
		Headers:          headers,
		Payload:          payload,
	})
}

// WriteAudit puts the record in the outbox of tx for mamori.audit.v1 (ADR 23).
func WriteAudit(ctx context.Context, tx pgx.Tx, record AuditRecord) error {
	tenant, err := tenancy.Require(ctx)
	if err != nil {
		return err
	}
	headers, err := buildHeaders(ctx)
	if err != nil {
		return err
	}
	message, err := auditfact.BuildMessage(product, tenant.ID, auditfact.Fact{
		ID:         ids.NewV7(),
		ActorLabel: auth.ReadActorLabel(ctx),
		ClientIP:   auth.ReadClientIP(ctx),
		Action:     record.Action,
		TargetType: record.TargetType,
		TargetID:   record.TargetID,
		Result:     auditfact.ResultSuccess,
		Reason:     record.Reason,
		Version:    record.Version,
		Details:    record.Details,
		OccurredAt: record.OccurredAt,
	}, headers)
	if err != nil {
		return fmt.Errorf("events: build audit fact: %w", err)
	}
	return outbox.Write(ctx, tx, message)
}

func buildHeaders(ctx context.Context) (map[string]string, error) {
	headers, err := cloudevent.BuildHeaders(ctx, auth.BuildEventActor(ctx, product))
	if err != nil {
		return nil, fmt.Errorf("events: build headers: %w", err)
	}
	return headers, nil
}
