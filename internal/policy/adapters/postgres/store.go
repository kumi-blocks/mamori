package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/errs"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-core/go/page"
	pgstore "github.com/kumi-blocks/libs/kumi-store/go/postgres"

	"github.com/kumi-blocks/mamori/internal/errcodes"
	"github.com/kumi-blocks/mamori/internal/platform/pgtx"
	"github.com/kumi-blocks/mamori/internal/policy/domain"
	"github.com/kumi-blocks/mamori/internal/policy/policyapi"
)

// Store is the policies of the tenant in ctx. Row level security keeps every query to that tenant.
type Store struct {
	pgtx.Runner
}

var (
	_ domain.UnitOfWork = (*Store)(nil)
	_ domain.Repository = (*Store)(nil)
	_ domain.Journal    = (*Store)(nil)
	_ domain.Reader     = (*Store)(nil)
	_ policyapi.Drafts  = (*Store)(nil)
)

func NewStore(db *pgstore.DB) *Store {
	return &Store{Runner: pgtx.NewRunner(db)}
}

const (
	policyColumns = `id, name, draft, draft_revision, published_version, published_revision, created_at, updated_at, published_metadata`

	insertPolicy = `INSERT INTO policies (tenant_id, ` + policyColumns + `, draft_metadata)
VALUES (current_setting('kumi.tenant_id')::uuid, $1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`

	updatePolicy = `UPDATE policies SET draft = $2, draft_revision = $3, published_version = $4, published_revision = $5, updated_at = $6,
published_metadata = $7, draft_metadata = $8
WHERE id = $1`

	insertVersion = `INSERT INTO policy_versions (tenant_id, policy_id, version, content, reverted_from, published_by, published_at)
VALUES (current_setting('kumi.tenant_id')::uuid, $1, $2, $3, $4, $5, $6)`

	selectVersion = `SELECT policy_id, version, content, reverted_from, published_by, published_at
FROM policy_versions WHERE policy_id = $1 AND version = $2`

	bindingColumns = `name, policy_id, mode, revision, updated_at`

	upsertBinding = `INSERT INTO contexts (tenant_id, ` + bindingColumns + `)
VALUES (current_setting('kumi.tenant_id')::uuid, $1, $2, $3, $4, $5)
ON CONFLICT (tenant_id, name) DO UPDATE
SET policy_id = EXCLUDED.policy_id, mode = EXCLUDED.mode, revision = EXCLUDED.revision, updated_at = EXCLUDED.updated_at
WHERE contexts.revision = EXCLUDED.revision - 1`
)

func (s *Store) CreatePolicy(ctx context.Context, p domain.Policy) error {
	draft, err := json.Marshal(p.Draft)
	if err != nil {
		return fmt.Errorf("policy: encode draft: %w", err)
	}
	return s.Write(ctx, "create_policy", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, insertPolicy, p.ID, p.Name, draft, p.Revision, p.Version, p.PublishedRevision, p.CreatedAt, p.UpdatedAt,
			toKeys(p.PublishedReads), toKeys(p.Draft.ReadMetadata()))
		if pgtx.IsUniqueViolation(err) {
			return errs.New(errcodes.AlreadyExists, "a policy with this name already exists")
		}
		return err
	})
}

func (s *Store) LockPolicy(ctx context.Context, id ids.UUID) (domain.Policy, error) {
	return s.loadPolicy(ctx, "lock_policy", s.Write, `SELECT `+policyColumns+` FROM policies WHERE id = $1 FOR UPDATE`, id)
}

func (s *Store) FindPolicy(ctx context.Context, id ids.UUID) (domain.Policy, error) {
	return s.loadPolicy(ctx, "find_policy", s.Read, `SELECT `+policyColumns+` FROM policies WHERE id = $1`, id)
}

func (s *Store) LoadDraft(ctx context.Context, policyID ids.UUID) (policyapi.Draft, error) {
	p, err := s.FindPolicy(ctx, policyID)
	if errs.HasCode(err, errs.NotFound) {
		return policyapi.Draft{}, errs.New(errcodes.UnknownPolicy, "no policy has this id")
	}
	return policyapi.Draft{PolicyID: p.ID, Revision: p.Revision, Content: p.Draft}, err
}

type runFunc func(ctx context.Context, operation string, fn func(ctx context.Context, tx pgx.Tx) error) error

func (s *Store) loadPolicy(ctx context.Context, operation string, run runFunc, sql string, id ids.UUID) (domain.Policy, error) {
	var p domain.Policy
	err := run(ctx, operation, func(ctx context.Context, tx pgx.Tx) error {
		var (
			draft     []byte
			published []string
		)
		row := tx.QueryRow(ctx, sql, id)
		err := row.Scan(&p.ID, &p.Name, &draft, &p.Revision, &p.Version, &p.PublishedRevision, &p.CreatedAt, &p.UpdatedAt, &published)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.New(errs.NotFound, "policy not found")
		}
		if err != nil {
			return err
		}
		p.PublishedReads = toReads(published)
		return json.Unmarshal(draft, &p.Draft)
	})
	if err != nil {
		return domain.Policy{}, err
	}
	return p, nil
}

// toKeys is the column of the keys some rules read. NULL is every key.
func toKeys(reads domain.MetadataReads) []string {
	switch {
	case reads.All:
		return nil
	case reads.Keys == nil:
		return []string{}
	default:
		return reads.Keys
	}
}

func toReads(keys []string) domain.MetadataReads {
	return domain.MetadataReads{All: keys == nil, Keys: keys}
}

func (s *Store) SavePolicy(ctx context.Context, p domain.Policy) error {
	draft, err := json.Marshal(p.Draft)
	if err != nil {
		return fmt.Errorf("policy: encode draft: %w", err)
	}
	return s.Write(ctx, "save_policy", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, updatePolicy, p.ID, draft, p.Revision, p.Version, p.PublishedRevision, p.UpdatedAt,
			toKeys(p.PublishedReads), toKeys(p.Draft.ReadMetadata()))
		return err
	})
}

func (s *Store) CreateVersion(ctx context.Context, v domain.Version) error {
	content, err := json.Marshal(v.Content)
	if err != nil {
		return fmt.Errorf("policy: encode version: %w", err)
	}
	return s.Write(ctx, "create_version", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, insertVersion, v.PolicyID, v.Number, content, v.RevertedFrom, v.PublishedBy, v.PublishedAt)
		return err
	})
}

func (s *Store) LoadVersion(ctx context.Context, policyID ids.UUID, number int64) (domain.Version, error) {
	var version domain.Version
	err := s.Read(ctx, "load_version", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		version, err = loadVersion(ctx, tx, policyID, number)
		return err
	})
	return version, err
}

func loadVersion(ctx context.Context, tx pgx.Tx, policyID ids.UUID, number int64) (domain.Version, error) {
	var (
		v       domain.Version
		content []byte
	)
	err := tx.QueryRow(ctx, selectVersion, policyID, number).
		Scan(&v.PolicyID, &v.Number, &content, &v.RevertedFrom, &v.PublishedBy, &v.PublishedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Version{}, errs.New(errs.NotFound, "policy version not found")
	}
	if err != nil {
		return domain.Version{}, err
	}
	if err = json.Unmarshal(content, &v.Content); err != nil {
		return domain.Version{}, fmt.Errorf("policy: decode version %d of %s: %w", number, policyID, err)
	}
	return v, nil
}

func (s *Store) LockBinding(ctx context.Context, name string) (domain.Binding, error) {
	b := domain.Binding{Context: name}
	err := s.Write(ctx, "lock_binding", func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT `+bindingColumns+` FROM contexts WHERE name = $1 FOR UPDATE`, name).
			Scan(&b.Context, &b.PolicyID, &b.Mode, &b.Revision, &b.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return b, err
}

func (s *Store) SaveBinding(ctx context.Context, b domain.Binding) error {
	return s.Write(ctx, "save_binding", func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, upsertBinding, b.Context, b.PolicyID, b.Mode, b.Revision, b.UpdatedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.New(errcodes.RevisionMismatch, "another request changed the context at the same time")
		}
		return nil
	})
}

func (s *Store) ListPolicies(ctx context.Context, req page.Request) ([]domain.PolicySummary, error) {
	after := ids.Nil
	if req.After != nil {
		after = req.After.ID
	}
	const sql = `SELECT id, name, draft_revision, published_version, created_at, updated_at
FROM policies WHERE id > $1 ORDER BY id LIMIT $2`
	return list(ctx, s, "list_policies", sql, func(row pgx.CollectableRow) (domain.PolicySummary, error) {
		var p domain.PolicySummary
		err := row.Scan(&p.ID, &p.Name, &p.Revision, &p.Version, &p.CreatedAt, &p.UpdatedAt)
		return p, err
	}, after, req.FetchLimit())
}

func (s *Store) ListVersions(ctx context.Context, policyID ids.UUID, req page.Request) ([]domain.VersionSummary, error) {
	var before *string
	if req.After != nil {
		before = &req.After.Key
	}
	const sql = `SELECT version, reverted_from, published_by, published_at
FROM policy_versions WHERE policy_id = $1 AND ($2::text IS NULL OR version < $2::text::bigint) ORDER BY version DESC LIMIT $3`
	return list(ctx, s, "list_versions", sql, func(row pgx.CollectableRow) (domain.VersionSummary, error) {
		var v domain.VersionSummary
		err := row.Scan(&v.Number, &v.RevertedFrom, &v.PublishedBy, &v.PublishedAt)
		return v, err
	}, policyID, before, req.FetchLimit())
}

func (s *Store) ListBindings(ctx context.Context, req page.Request) ([]domain.Binding, error) {
	after := ""
	if req.After != nil {
		after = req.After.Key
	}
	const sql = `SELECT ` + bindingColumns + ` FROM contexts WHERE name > $1 ORDER BY name LIMIT $2`
	return list(ctx, s, "list_bindings", sql, func(row pgx.CollectableRow) (domain.Binding, error) {
		var b domain.Binding
		err := row.Scan(&b.Context, &b.PolicyID, &b.Mode, &b.Revision, &b.UpdatedAt)
		return b, err
	}, after, req.FetchLimit())
}

func list[T any](ctx context.Context, s *Store, operation, sql string, scan pgx.RowToFunc[T], args ...any) ([]T, error) {
	var out []T
	err := s.Read(ctx, operation, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, scan)
		return err
	})
	return out, err
}
