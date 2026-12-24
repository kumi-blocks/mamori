package domain

import (
	"strings"
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"

	"github.com/kumi-blocks/mamori/internal/errcodes"
)

// Policy has a draft that changes and versions that do not. Version 0 means it was never published.
type Policy struct {
	ID       ids.UUID
	Name     string
	Draft    Content
	Revision int64
	Version  int64
	// PublishedRevision is the draft revision the current version came from, 0 when it came from a revert.
	PublishedRevision int64
	// PublishedReads is the metadata the version in force reads.
	PublishedReads MetadataReads
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type Version struct {
	PolicyID     ids.UUID
	Number       int64
	Content      Content
	RevertedFrom int64
	PublishedBy  string
	PublishedAt  time.Time
}

func NewPolicy(id ids.UUID, name string, draft Content, now time.Time) (Policy, error) {
	if err := draft.Validate(); err != nil {
		return Policy{}, err
	}
	return Policy{ID: id, Name: name, Draft: draft, Revision: 1, CreatedAt: now, UpdatedAt: now}, nil
}

// EditDraft replaces the draft that was read at revision, so that two people do not overwrite each other.
func (p *Policy) EditDraft(draft Content, revision int64, now time.Time) error {
	if p.Revision != revision {
		return refuseRevision(p.Revision)
	}
	if err := draft.Validate(); err != nil {
		return err
	}
	p.Draft, p.Revision, p.UpdatedAt = draft, p.Revision+1, now
	return nil
}

// Publish makes the draft read at revision the next version. Publishing the revision in force changes nothing and
// answers false. The draft is checked again, because the checks may be stricter than when it was saved.
func (p *Policy) Publish(revision int64, by string, now time.Time) (Version, bool, error) {
	if p.Revision != revision {
		return Version{}, false, refuseRevision(p.Revision)
	}
	if p.PublishedRevision == revision {
		return Version{}, false, nil
	}
	if err := p.Draft.Validate(); err != nil {
		return Version{}, false, err
	}
	p.Version++
	p.PublishedRevision, p.PublishedReads, p.UpdatedAt = revision, p.Draft.ReadMetadata(), now
	return Version{PolicyID: p.ID, Number: p.Version, Content: p.Draft, PublishedBy: by, PublishedAt: now}, true, nil
}

// Revert publishes the content of target again as the next version and leaves the draft alone. current is the version in
// force the caller saw.
func (p *Policy) Revert(target Version, current int64, by string, now time.Time) (Version, error) {
	if p.Version != current {
		return Version{}, errs.Newf(errcodes.RevisionMismatch, "the version in force is %d", p.Version)
	}
	if err := target.Content.Validate(); err != nil {
		return Version{}, err
	}
	p.Version++
	p.PublishedRevision, p.PublishedReads, p.UpdatedAt = 0, target.Content.ReadMetadata(), now
	return Version{
		PolicyID: p.ID, Number: p.Version, Content: target.Content, RevertedFrom: target.Number, PublishedBy: by, PublishedAt: now,
	}, nil
}

// ReadKeptMetadata is the metadata a decision of this policy keeps. The draft is there so that a new rule has a past to be
// simulated on before it is published.
func (p *Policy) ReadKeptMetadata() MetadataReads {
	return p.PublishedReads.Join(p.Draft.ReadMetadata())
}

func refuseRevision(current int64) error {
	return errs.Newf(errcodes.RevisionMismatch, "the current revision is %d", current)
}

type Mode string

const (
	ModeOff      Mode = "off"
	ModeAdvisory Mode = "advisory"
	ModeEnforce  Mode = "enforce"
)

// ledgerService owns the contexts named after it: kura:<ledger id>.
const (
	ledgerService       = "kura"
	ledgerContextPrefix = ledgerService + ":"
)

// Binding is the policy a context decides with. Revision 0 means the context is not bound.
type Binding struct {
	Context   string
	PolicyID  ids.UUID
	Mode      Mode
	Revision  int64
	UpdatedAt time.Time
}

// CheckContextName refuses a context of the ledger that names no ledger: a person would take the ledger as controlled.
func CheckContextName(name string) error {
	ledger, ok := strings.CutPrefix(name, ledgerContextPrefix)
	if !ok {
		return nil
	}
	if id, err := ids.Parse(ledger); err != nil || id.String() != ledger {
		return errs.New(errcodes.ContextReserved, "after kura: comes the id of a ledger")
	}
	return nil
}

// CheckContextOwner refuses a transaction in the context of somebody else: the ones of a ledger take only the ledger, and
// a service of Kumi has no others. service is empty for an app of the tenant.
func CheckContextOwner(name, service string) error {
	owner := ""
	if strings.HasPrefix(name, ledgerContextPrefix) {
		owner = ledgerService
	}
	switch service {
	case owner:
		return CheckContextName(name)
	case "":
		return errs.New(errcodes.ContextReserved, "a context that starts with kura: belongs to the ledger")
	default:
		return errs.Newf(errcodes.ContextReserved, "the service %s has no such context", service)
	}
}

// Bind changes what the binding read at revision uses. Asking again for what is already there changes nothing and
// answers false.
func (b Binding) Bind(policyID ids.UUID, mode Mode, revision int64, now time.Time) (Binding, bool, error) {
	if b.Revision == revision+1 && b.PolicyID == policyID && b.Mode == mode {
		return b, false, nil
	}
	if b.Revision != revision {
		return Binding{}, false, refuseRevision(b.Revision)
	}
	return Binding{Context: b.Context, PolicyID: policyID, Mode: mode, Revision: revision + 1, UpdatedAt: now}, true, nil
}

// InForce is the version a context decides with now. Version 0 means the context is not bound.
type InForce struct {
	Mode     Mode
	PolicyID ids.UUID
	Version  int64
	// Keeps is the metadata that stays with the decision: what the version in force and the draft read.
	Keeps MetadataReads
}
