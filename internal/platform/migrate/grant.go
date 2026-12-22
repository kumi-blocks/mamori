package migrate

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// checkScopedRole refuses a role that row level security would not hold: a superuser, a role with BYPASSRLS, or
// the role that runs the migrations and owns the tables, which could turn the policies off.
func checkScopedRole(ctx context.Context, conn *pgx.Conn, kind, role string) error {
	if role == "" {
		return nil
	}
	var ignoresRLS, ownsTables bool
	err := conn.QueryRow(ctx, "SELECT rolsuper OR rolbypassrls, pg_has_role(oid, current_user, 'USAGE') FROM pg_roles WHERE rolname = $1", role).
		Scan(&ignoresRLS, &ownsTables)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%s role %q does not exist", kind, role)
	}
	if err != nil {
		return fmt.Errorf("read %s role %q: %w", kind, role, err)
	}
	if ignoresRLS {
		return fmt.Errorf("%s role %q is a superuser or has BYPASSRLS, so row level security would not apply to it", kind, role)
	}
	if ownsTables {
		return fmt.Errorf("%s role %q is, or inherits, the role that owns the tables", kind, role)
	}
	return nil
}

func grantAccess(ctx context.Context, conn *pgx.Conn, schema, role string) error {
	if role == "" {
		return nil
	}
	quotedSchema, quotedRole := pgx.Identifier{schema}.Sanitize(), pgx.Identifier{role}.Sanitize()
	for _, statement := range []string{
		"GRANT USAGE ON SCHEMA " + quotedSchema + " TO " + quotedRole,
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA " + quotedSchema + " TO " + quotedRole,
		"REVOKE ALL ON " + pgx.Identifier{schema, VersionTable}.Sanitize() + " FROM " + quotedRole,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}
