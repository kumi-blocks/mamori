package domain

import (
	"context"
	"math"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"

	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// Key is the Idempotency-Key of a request, which belongs to the client that sent it.
type Key struct {
	ClientID string
	Value    string
}

// Opening is what a request starts from: the decision its key already has, if any, and the policy version in force.
type Opening struct {
	Existing *Decision
	// Request is what was kept of the request of Existing. It is nil once the cleanup deleted it.
	Request *Request
	InForce policyapi.InForce
}

// IsRepeatedBy is false also when nothing is left to compare sent with.
func (o Opening) IsRepeatedBy(sent Request) (bool, error) {
	if o.Request == nil {
		return false, nil
	}
	return o.Request.IsRepeatedBy(sent)
}

// Reserved answers one reservation: the total of the counter with it, or that it did not fit.
type Reserved struct {
	Total    int64
	Accepted bool
}

// Bound says how a reservation treats the ceiling.
type Bound int

const (
	// BoundCeiling accepts what fits under the ceiling.
	BoundCeiling Bound = iota
	// BoundNone counts past the ceiling, as advisory mode does.
	BoundNone
	// BoundDenials counts past the ceiling of a limit that asks for review, which is what a person approves, and never past
	// the one of a limit that denies.
	BoundDenials
)

// Hold is what an attempt takes from the counters. The zero value takes nothing.
type Hold struct {
	Reservations []Reservation
	Bound        Bound
	// Used counts it as confirmed at once, for a transaction that already happened. It needs BoundNone.
	Used bool
}

// ReadBound is the most the counter of r may reach with it.
func (h Hold) ReadBound(r Reservation) int64 {
	if h.Bound == BoundCeiling || (h.Bound == BoundDenials && r.OnExceed == policyapi.EffectDeny) {
		return r.Ceiling
	}
	return math.MaxInt64
}

// Store is the write side. Every method but RunInTx joins its transaction. A transaction locks the decision before the
// counters, and the counters in the order of the reservations.
type Store interface {
	RunInTx(ctx context.Context, fn func(ctx context.Context) error) error

	// Open takes key until the end of the transaction, or answers KUMI-0009 when another request has it.
	Open(ctx context.Context, key Key, contextName string) (Opening, error)
	ReadInForce(ctx context.Context, contextName string) (policyapi.InForce, error)
	LoadPolicy(ctx context.Context, inForce policyapi.InForce) (*policyapi.Compiled, error)

	// LockDecision finds only a decision of clientID, with the reservations of its attempt.
	LockDecision(ctx context.Context, id ids.UUID, clientID string) (Decision, []Reservation, error)
	// LockReviewed finds a decision of any client.
	LockReviewed(ctx context.Context, id ids.UUID) (Reviewed, error)
	// LockNextLapsed skips the decisions another transaction holds and those in skip.
	LockNextLapsed(ctx context.Context, now time.Time, skip []ids.UUID) (Decision, []Reservation, bool, error)

	// CreateDecision and SaveAttempt write the attempt and then take hold, in one round trip that ends in the counters:
	// a busy counter is locked only from there to the commit. They answer each reservation, in order. When one was not
	// accepted, ReviseAttempt has to correct what was written.
	CreateDecision(ctx context.Context, decision Decision, request Request, hold Hold) ([]Reserved, error)
	SaveAttempt(ctx context.Context, decision Decision, request Request, hold Hold) ([]Reserved, error)
	// TakeBack takes the reservations of an attempt that gives way out of the counters. next is what the new attempt will
	// ask for: the counters of both are locked here, in order.
	TakeBack(ctx context.Context, contextName string, held, next []Reservation) error
	// ReviseAttempt writes the answer the counters changed. When it is not an allow anymore, the attempt holds nothing:
	// the reservations in accepted leave the counters.
	ReviseAttempt(ctx context.Context, decision Decision, accepted []Reservation) error

	// SaveReviewed writes the answer of a person and takes hold, as CreateDecision does.
	SaveReviewed(ctx context.Context, reviewed Reviewed, hold Hold) ([]Reserved, error)

	// ReadTotals answers the total of each counter, in the order of reservations.
	ReadTotals(ctx context.Context, contextName string, reservations []Reservation) ([]int64, error)
	// SaveReturned saves a decision that ended without the transaction and takes its reservations out of the counters.
	SaveReturned(ctx context.Context, decision Decision, reservations []Reservation) error
	// SaveConfirmed saves a confirmed decision, adds its amount to the confirmed part and answers the new totals. held
	// says whether the counters still have the reservations, which then leave the reserved part.
	SaveConfirmed(ctx context.Context, decision Decision, reservations []Reservation, held bool) ([]int64, error)

	// ReadOldestLapsed answers the earliest deadline that passed and still holds its reservation, or nil.
	ReadOldestLapsed(ctx context.Context, now time.Time) (*time.Time, error)
	// DeleteRequests and DeleteCounters answer how many rows they took, up to limit. A counter with something reserved
	// stays whatever its age, and so does the request of an open decision. A request goes with its reservations.
	DeleteRequests(ctx context.Context, before time.Time, limit int) (int64, error)
	DeleteCounters(ctx context.Context, before time.Time, limit int) (int64, error)

	// RecordOutcome writes the event and the audit fact of a deny or a review.
	RecordOutcome(ctx context.Context, decision Decision) error
	// RecordReview writes the event of a review that ended, and the audit fact when a person ended it.
	RecordReview(ctx context.Context, decision Decision, review *Review) error
}

// Filter narrows the list of decisions. An empty field does not filter.
type Filter struct {
	Context string
	Verdict policyapi.Effect
}

type Reader interface {
	ListDecisions(ctx context.Context, filter Filter, req page.Request) ([]Decision, error)
	// ListOpenReviews answers what waits for a person at now, from the oldest to the newest.
	ListOpenReviews(ctx context.Context, contextName string, now time.Time, req page.Request) ([]Decision, error)
	FindDecision(ctx context.Context, id ids.UUID) (Reviewed, error)
	FindOwnDecision(ctx context.Context, id ids.UUID, clientID string) (Decision, error)
}
