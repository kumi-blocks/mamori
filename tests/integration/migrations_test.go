//go:build integration

package integration

import (
	"io/fs"
	"log/slog"
	"net/url"
	"path"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/kumi-blocks/libs/kumi-core/go/ids"
	"github.com/kumi-blocks/libs/kumi-testkit/go/pgtest"

	"github.com/kumi-blocks/mamori/internal/platform/migrate"
	"github.com/kumi-blocks/mamori/migrations"
)

// readUntil is the migrations up to the file name last.
func readUntil(t *testing.T, last string) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	err := fs.WalkDir(migrations.FS, "mamori", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Base(name) > last {
			return err
		}
		data, err := fs.ReadFile(migrations.FS, name)
		out[name] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// createOwnedDatabase answers how its owner and the superuser reach a new database.
func createOwnedDatabase(t *testing.T, name, ownerRole string) (owner, admin string) {
	t.Helper()
	if _, err := connect(t, adminURL, ids.Nil).Exec(t.Context(), "CREATE DATABASE "+name+" OWNER "+ownerRole); err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	target.Path = "/" + name
	admin = target.String()
	target.User = url.UserPassword(ownerRole, ownerRole)
	return target.String(), admin
}

func migrateUp(t *testing.T, databaseURL string, source fs.FS) error {
	t.Helper()
	migrator, err := migrate.New(slog.New(slog.DiscardHandler), migrate.Options{
		DatabaseURL: databaseURL, AppRole: pgtest.AppRole, JobsRole: jobsRole, Source: source, BaseSchema: baseSchema,
	})
	if err != nil {
		t.Fatal(err)
	}
	return migrator.Up(t.Context())
}

// The owner of an environment is not a superuser, so row level security holds it too: it has to be lifted, or the
// migration would find no policy and say that all is well.
func TestTheMigrationSeesThePoliciesOfEveryTenant(t *testing.T) {
	const (
		reads    = `{"rules":[{"code":"r","expression":"metadata.a == \"b\""}]}`
		readsNot = `{"rules":[{"code":"r","expression":"amount > 1"}]}`
		role     = "migration_owner"

		insertPublished = `WITH p AS (
    INSERT INTO policies (tenant_id, id, name, draft, draft_revision, published_version, published_revision, created_at, updated_at)
    VALUES (gen_random_uuid(), gen_random_uuid(), 'p', $1, 1, 1, 1, now(), now()) RETURNING tenant_id, id
) INSERT INTO policy_versions (tenant_id, policy_id, version, content, published_by, published_at)
SELECT tenant_id, id, 1, $2, 'x', now() FROM p`
	)
	if _, err := connect(t, adminURL, ids.Nil).Exec(t.Context(), "CREATE ROLE "+role+" LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '"+role+"'"); err != nil {
		t.Fatal(err)
	}
	// prepare has the policies of two tenants as the version before left them.
	prepare := func(t *testing.T, name, draft, published string) (string, *pgx.Conn) {
		t.Helper()
		owner, admin := createOwnedDatabase(t, name, role)
		if err := migrateUp(t, owner, readUntil(t, "00009_kept_metadata.sql")); err != nil {
			t.Fatal(err)
		}
		conn := connect(t, admin, ids.Nil)
		for _, content := range [][2]string{{readsNot, readsNot}, {draft, published}} {
			if _, err := conn.Exec(t.Context(), insertPublished, content[0], content[1]); err != nil {
				t.Fatal(err)
			}
		}
		return owner, conn
	}

	t.Run("none reads metadata", func(t *testing.T) {
		owner, conn := prepare(t, "migration_filled", readsNot, readsNot)
		if err := migrateUp(t, owner, migrations.FS); err != nil {
			t.Fatal(err)
		}
		if filled := queryInt(t, conn, `SELECT count(*) FROM policies WHERE draft_metadata = '{}' AND published_metadata = '{}'`); filled != 2 {
			t.Errorf("%d policies filled, want 2", filled)
		}
		if forced := queryInt(t, conn, `SELECT count(*) FROM pg_class WHERE relname IN ('policies', 'policy_versions') AND relforcerowsecurity`); forced != 2 {
			t.Errorf("%d tables hold their owner to row level security, want 2", forced)
		}
	})
	for name, content := range map[string][2]string{"draft": {reads, readsNot}, "version": {readsNot, reads}} {
		t.Run("the "+name+" reads metadata", func(t *testing.T) {
			owner, _ := prepare(t, "migration_"+name, content[0], content[1])
			if err := migrateUp(t, owner, migrations.FS); err == nil || !strings.Contains(err.Error(), "a policy reads metadata") {
				t.Fatalf("migration = %v, want it refused", err)
			}
		})
	}
}
