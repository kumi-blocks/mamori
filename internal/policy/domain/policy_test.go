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
}

func TestAContextTakesOnlyItsOwner(t *testing.T) {
	const ledger = "kura:01993f1a-7b20-7c10-8a5e-1f6a2b3c4d01"
	for _, tc := range []struct {
		context, service string
		named, used      bool
	}{
		{"pix", "", true, true},
		{"kurant", "", true, true},
		{"pix", "kura", true, false},
		{ledger, "kura", true, true},
		{ledger, "", true, false},
		{ledger, "kanri", true, false},
		{"kura:main", "kura", false, false},
		{"kura:", "kura", false, false},
		{"kura:01993F1A-7B20-7C10-8A5E-1F6A2B3C4D01", "kura", false, false},
		{"kura:01993f1a7b207c108a5e1f6a2b3c4d01", "kura", false, false},
	} {
		if err := CheckContextName(tc.context); (err == nil) != tc.named {
			t.Errorf("name %s = %v, want accepted %v", tc.context, err, tc.named)
		}
		err := CheckContextOwner(tc.context, tc.service)
		if (err == nil) != tc.used || (err != nil && !errs.HasCode(err, errcodes.ContextReserved)) {
			t.Errorf("%s by %q = %v, want accepted %v", tc.context, tc.service, err, tc.used)
		}
	}
}
