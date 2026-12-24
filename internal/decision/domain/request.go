package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"

	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

const (
	DefaultReservation = 15 * time.Minute
	// MinApprovedReservation is how long an approval holds the limits at least. The caller is not waiting when a person
	// approves: it learns later, by an event or by asking, and a lost approval would need another review.
	MinApprovedReservation = 24 * time.Hour
)

// Party is one end of the transaction. An empty field did not come in the request.
type Party struct {
	Account string `json:"account,omitempty"`
	Group   string `json:"group,omitempty"`
}

func (p Party) toFields() map[string]string {
	fields := make(map[string]string, 2)
	if p.Account != "" {
		fields[policyapi.KeyAccount] = p.Account
	}
	if p.Group != "" {
		fields[policyapi.KeyGroup] = p.Group
	}
	return fields
}

// UnguardedReason is why nobody asked before the transaction. An alert tells them apart: only one is a failure.
type UnguardedReason string

const (
	// UnguardedObserved is a caller that only reports, to try a policy.
	UnguardedObserved UnguardedReason = "observed"
	// UnguardedUnavailable is a caller that went on because it could not get an answer.
	UnguardedUnavailable UnguardedReason = "unavailable"
	// UnguardedSuperseded is a transaction whose decision gave way to another request of the same key meanwhile.
	UnguardedSuperseded UnguardedReason = "superseded"
)

const (
	// MaxUnguardedAge is how late a caller may report a transaction: the longest period of a limit.
	MaxUnguardedAge = 31 * 24 * time.Hour
	// maxClockSkew is how far ahead the clock of a caller may be.
	maxClockSkew = time.Minute
)

// Unguarded is a transaction that happened without a decision.
type Unguarded struct {
	OccurredAt time.Time       `json:"occurred_at"`
	Reason     UnguardedReason `json:"reason"`
}

// CheckAge refuses a time that would count in a period nobody can check.
func (u Unguarded) CheckAge(now time.Time) error {
	var message string
	switch {
	case u.OccurredAt.After(now.Add(maxClockSkew)):
		message = "must not be in the future"
	case u.OccurredAt.Before(now.Add(-MaxUnguardedAge)):
		message = "must be in the last 31 days"
	default:
		return nil
	}
	return errs.New(errs.ValidationFailed, "the request has invalid fields").
		WithFields(errs.FieldError{Field: "body.occurred_at", Code: errs.InvalidField.Code, Message: message})
}

type Request struct {
	Context     string            `json:"context"`
	Operation   string            `json:"operation"`
	Asset       string            `json:"asset"`
	Amount      int64             `json:"amount"`
	Source      Party             `json:"source"`
	Destination Party             `json:"destination"`
	InitiatorID string            `json:"initiator_id,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	// Dropped is the metadata that came and is not in Metadata anymore. Only a request read back has it.
	Dropped *policyapi.Dropped `json:"dropped,omitempty"`
	// Reads is which metadata was kept, by the policy of when the request came. Only a request read back has it.
	Reads     policyapi.MetadataReads `json:"reads,omitzero"`
	ExpiresIn time.Duration           `json:"expires_in"`
	Unguarded *Unguarded              `json:"unguarded,omitempty"`
}

// ToInput is what the rules read. The time is the server's: a caller says when only for what already happened, which
// decides nothing and would otherwise use up the limits of another day.
func (r Request) ToInput(now time.Time) policyapi.Input {
	if r.Unguarded != nil {
		now = r.Unguarded.OccurredAt
	}
	initiator := map[string]string{}
	if r.InitiatorID != "" {
		initiator[policyapi.KeyID] = r.InitiatorID
	}
	return policyapi.Input{
		Context: r.Context, Operation: r.Operation, Asset: r.Asset, Amount: r.Amount, Source: r.Source.toFields(),
		Destination: r.Destination.toFields(), Initiator: initiator, Metadata: r.Metadata, Dropped: r.Dropped, At: now,
	}
}

// Keep is the request as it is stored, with only the metadata some rule reads. It comes after the evaluation, which
// takes all of it.
func (r Request) Keep(inForce policyapi.InForce) Request {
	return r.keepOnly(inForce.Keeps)
}

func (r Request) keepOnly(reads policyapi.MetadataReads) Request {
	r.Metadata, r.Dropped = reads.Split(r.Metadata)
	r.Reads = reads
	return r
}

// IsRepeatedBy tells whether sent, which has all its metadata, is the request r was read back from. The policy may have
// changed in between, so sent is cut by what was kept of r and not by what would be kept now. The metadata nobody kept
// cannot be compared. Encoding sorts the rest, so its order does not matter.
func (r Request) IsRepeatedBy(sent Request) (bool, error) {
	sent = sent.keepOnly(r.Reads)
	r.Dropped, sent.Dropped = nil, nil
	kept, err := json.Marshal(r)
	if err != nil {
		return false, fmt.Errorf("decision: encode kept request: %w", err)
	}
	again, err := json.Marshal(sent)
	if err != nil {
		return false, fmt.Errorf("decision: encode request: %w", err)
	}
	return bytes.Equal(kept, again), nil
}
