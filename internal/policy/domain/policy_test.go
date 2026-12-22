package domain

import (
	"testing"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/errcodes"
)

func TestDraftRevisionGuardsEditAndPublish(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	policy, err := NewPolicy(ids.NewV7(), "pix", Content{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = policy.EditDraft(Content{}, 1, now); err != nil {
		t.Fatal(err)
	}
	if err = policy.EditDraft(Content{}, 1, now); !errs.HasCode(err, errcodes.RevisionMismatch) {
		t.Fatalf("a second edit of revision 1 = %v, want a mismatch", err)
	}
	if _, _, err = policy.Publish(1, "ana", now); !errs.HasCode(err, errcodes.RevisionMismatch) {
		t.Fatalf("publishing what nobody reads anymore = %v, want a mismatch", err)
	}
}

func TestPublishConvergesAndRevertMakesANewVersion(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	policy, err := NewPolicy(ids.NewV7(), "pix", Content{}, now)
	if err != nil {
		t.Fatal(err)
	}
	first, changed, err := policy.Publish(1, "ana", now)
	if err != nil || !changed || first.Number != 1 {
		t.Fatalf("publish = %+v, %v, %v", first, changed, err)
	}
	if _, changed, err = policy.Publish(1, "ana", now); err != nil || changed || policy.Version != 1 {
		t.Fatalf("publishing twice made version %d, %v, %v", policy.Version, changed, err)
	}
	reverted, err := policy.Revert(first, 1, "bia", now)
	if err != nil || reverted.Number != 2 || reverted.RevertedFrom != 1 {
		t.Fatalf("revert = %+v, %v", reverted, err)
	}
	if _, changed, err = policy.Publish(1, "ana", now); err != nil || !changed || policy.Version != 3 {
		t.Fatalf("publishing the draft after a revert made version %d, %v, %v", policy.Version, changed, err)
	}
}

func TestBindIsGuardedAndConverges(t *testing.T) {
	now := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	policyID := ids.NewV7()
	bound, changed, err := Binding{Context: "pix-out"}.Bind(policyID, ModeAdvisory, 0, now)
	if err != nil || !changed || bound.Revision != 1 {
		t.Fatalf("bind = %+v, %v, %v", bound, changed, err)
	}
	if again, repeated, bindErr := bound.Bind(policyID, ModeAdvisory, 0, now); bindErr != nil || repeated || again != bound {
		t.Fatalf("the same bind again = %+v, %v, %v", again, repeated, bindErr)
	}
	if _, _, err = bound.Bind(policyID, ModeEnforce, 0, now); !errs.HasCode(err, errcodes.RevisionMismatch) {
		t.Fatalf("a bind over an unseen change = %v, want a mismatch", err)
	}
	if err = CheckContext("kura:ledger"); !errs.HasCode(err, errcodes.ContextReserved) {
		t.Fatalf("a ledger context = %v, want it refused", err)
	}
}
