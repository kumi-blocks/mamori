// Package policyapi is what other modules use of the policies: the version a context decides with, ready to evaluate.
package policyapi

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/kumi-blocks/mamori/internal/policy/domain"
)

type (
	Assessment  = domain.Assessment
	Charge      = domain.Charge
	Compiled    = domain.Compiled
	Effect      = domain.Effect
	Finding     = domain.Finding
	FindingKind = domain.FindingKind
	Input       = domain.Input
	Measure     = domain.Measure
	Mode        = domain.Mode
	Reason      = domain.Reason
)

const (
	EffectAllow  = domain.EffectAllow
	EffectReview = domain.EffectReview
	EffectDeny   = domain.EffectDeny

	MeasureAmount = domain.MeasureAmount

	ModeOff      = domain.ModeOff
	ModeAdvisory = domain.ModeAdvisory
	ModeEnforce  = domain.ModeEnforce

	KeyAccount = domain.KeyAccount
	KeyGroup   = domain.KeyGroup
	KeyID      = domain.KeyID

	MaxMetadataEntries     = domain.MaxMetadataEntries
	MaxMetadataKeyLength   = domain.MaxMetadataKeyLength
	MaxMetadataValueLength = domain.MaxMetadataValueLength
)

// InForce is the version a context decides with now.
type InForce = domain.InForce

// CheckContext refuses the names no caller of the API may use.
func CheckContext(name string) error { return domain.CheckContext(name) }

// Policies reads the version in force inside the transaction of the decision, so that a version published now decides
// the next one.
type Policies interface {
	// QueueInForce adds the read to batch, and fills out when its results are read. A context that is not bound gives
	// out version 0.
	QueueInForce(batch *pgx.Batch, name string, out *InForce)
	Load(ctx context.Context, tx pgx.Tx, inForce InForce) (*Compiled, error)
}
