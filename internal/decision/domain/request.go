package domain

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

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

type Request struct {
	Context     string            `json:"context"`
	Operation   string            `json:"operation"`
	Asset       string            `json:"asset"`
	Amount      int64             `json:"amount"`
	Source      Party             `json:"source"`
	Destination Party             `json:"destination"`
	InitiatorID string            `json:"initiator_id,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	ExpiresIn   time.Duration     `json:"expires_in"`
}

// ToInput is what the rules read. The time is the server's, never one the caller sends.
func (r Request) ToInput(now time.Time) policyapi.Input {
	initiator := map[string]string{}
	if r.InitiatorID != "" {
		initiator[policyapi.KeyID] = r.InitiatorID
	}
	return policyapi.Input{
		Context: r.Context, Operation: r.Operation, Asset: r.Asset, Amount: r.Amount, Source: r.Source.toFields(),
		Destination: r.Destination.toFields(), Initiator: initiator, Metadata: r.Metadata, At: now,
	}
}

// Hash tells one request from another under the same key. Encoding sorts the metadata, so its order does not matter.
func (r Request) Hash() ([]byte, error) {
	encoded, err := json.Marshal(r)
	if err != nil {
		return nil, fmt.Errorf("decision: encode request: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return sum[:], nil
}
