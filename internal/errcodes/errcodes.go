package errcodes

import "github.com/kumi-blocks/libs/kumi-core/go/errs"

var (
	InvalidPolicy      = errs.Define("MAMORI-0001", "invalid_policy", 422, 3, "Invalid policy")
	AlreadyExists      = errs.Define("MAMORI-0002", "already_exists", 409, 6, "Already exists")
	RevisionMismatch   = errs.Define("MAMORI-0003", "revision_mismatch", 409, 9, "Changed since it was read")
	UnknownPolicy      = errs.Define("MAMORI-0004", "unknown_policy", 422, 9, "Unknown policy")
	PolicyNotPublished = errs.Define("MAMORI-0005", "policy_not_published", 422, 9, "Policy not published")
	ContextReserved    = errs.Define("MAMORI-0006", "context_reserved", 422, 3, "Context reserved")
	ContextNotBound    = errs.Define("MAMORI-0007", "context_not_bound", 422, 9, "Context without a policy")
	AttemptMismatch    = errs.Define("MAMORI-0008", "attempt_mismatch", 409, 9, "Another attempt is current")
	DecisionNotOpen    = errs.Define("MAMORI-0009", "decision_not_open", 409, 9, "Decision not open")
	AmountOverflow     = errs.Define("MAMORI-0010", "amount_overflow", 422, 11, "Amount overflow")
	LimitDenies        = errs.Define("MAMORI-0011", "limit_denies", 409, 9, "A limit that denies does not fit it anymore")
	SelfApproval       = errs.Define("MAMORI-0012", "self_approval", 403, 7, "Who started a transaction does not approve it")
	SimulationOpen     = errs.Define("MAMORI-0013", "simulation_open", 409, 9, "Another simulation is open")
)

// ListMamori is every MAMORI code; the contract test fails when no route declares one of them.
func ListMamori() []errs.Definition {
	return []errs.Definition{
		InvalidPolicy, AlreadyExists, RevisionMismatch, UnknownPolicy, PolicyNotPublished, ContextReserved,
		ContextNotBound, AttemptMismatch, DecisionNotOpen, AmountOverflow, LimitDenies, SelfApproval, SimulationOpen,
	}
}

// ListCatalog is every code a Mamori route can answer besides the chain: the MAMORI codes and the KUMI codes of
// lookups, idempotency, cursors and the license.
func ListCatalog() []errs.Definition {
	return append(ListMamori(),
		errs.NotFound, errs.Conflict, errs.IdempotencyKeyRequired, errs.IdempotencyKeyReused, errs.IdempotencyInProgress,
		errs.InvalidCursor, errs.LicenseExpired,
	)
}
