package domain

import (
	"context"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"
)

type UnitOfWork interface {
	RunInTx(ctx context.Context, fn func(ctx context.Context) error) error
}

// Repository is the write side. The Lock methods hold the row until the end of the transaction.
type Repository interface {
	CreatePolicy(ctx context.Context, policy Policy) error
	LockPolicy(ctx context.Context, id ids.UUID) (Policy, error)
	SavePolicy(ctx context.Context, policy Policy) error
	CreateVersion(ctx context.Context, version Version) error
	LoadVersion(ctx context.Context, policyID ids.UUID, number int64) (Version, error)
	// LockBinding answers a binding with revision 0 when the context has none.
	LockBinding(ctx context.Context, name string) (Binding, error)
	SaveBinding(ctx context.Context, binding Binding) error
}

// Journal writes, in the transaction of the change, the event other services read and the fact of the audit trail.
type Journal interface {
	RecordPublished(ctx context.Context, policy Policy, version Version) error
	RecordBinding(ctx context.Context, before, after Binding) error
}

type PolicySummary struct {
	ID        ids.UUID
	Name      string
	Revision  int64
	Version   int64
	CreatedAt time.Time
	UpdatedAt time.Time
}

type VersionSummary struct {
	Number       int64
	RevertedFrom int64
	PublishedBy  string
	PublishedAt  time.Time
}

// Reader is the read side.
type Reader interface {
	ListPolicies(ctx context.Context, req page.Request) ([]PolicySummary, error)
	FindPolicy(ctx context.Context, id ids.UUID) (Policy, error)
	ListVersions(ctx context.Context, policyID ids.UUID, req page.Request) ([]VersionSummary, error)
	LoadVersion(ctx context.Context, policyID ids.UUID, number int64) (Version, error)
	ListBindings(ctx context.Context, req page.Request) ([]Binding, error)
}
