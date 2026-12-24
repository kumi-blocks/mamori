// Package decisionapi is what other modules use of the decisions: what was asked in the past and what became of it.
package decisionapi

import (
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/decision/domain"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

type Status = domain.Status

const (
	StatusConfirmed = domain.StatusConfirmed
	StatusReleased  = domain.StatusReleased
	StatusExpired   = domain.StatusExpired
)

// Past is the last attempt of a request. Input.At is when it was decided, or when it happened if nobody asked before.
type Past struct {
	ID ids.UUID
	// AskedAt is when the request came first. It is after Input.At only for an unguarded transaction.
	AskedAt         time.Time
	Input           policyapi.Input
	Mode            policyapi.Mode
	Verdict         policyapi.Effect
	Outcome         policyapi.Effect
	Status          Status
	Late            bool
	ConfirmedAmount *int64
	ExpiresAt       *time.Time
	SettledAt       *time.Time
	Unguarded       bool
}

// WasApproved is true when a person let it go on. Without enforce the app goes on whatever the policy says.
func (p Past) WasApproved() bool {
	return !p.Unguarded && p.Mode == policyapi.ModeEnforce && p.Verdict == policyapi.EffectReview && p.Outcome == policyapi.EffectAllow
}

// Position is where a reading of the history stopped.
type Position struct {
	AskedAt time.Time
	ID      ids.UUID
}

type History interface {
	// ReadHistory answers what was asked in a context after a position and before until, the oldest first. A request past
	// its retention is not there.
	ReadHistory(ctx context.Context, contextName string, after Position, until time.Time, limit int) ([]Past, error)
}
