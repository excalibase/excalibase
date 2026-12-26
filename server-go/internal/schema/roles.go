package schema

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/pgscram"
)

// GetRoles returns the project's own roles from pg_roles: not the predefined ones, and not the platform's.
func (i *Introspector) GetRoles(ctx context.Context, db *sql.DB) ([]RoleInfo, error) {
	rows, err := db.QueryContext(ctx, rolesQuery)
	if err != nil {
		return nil, fmt.Errorf("query roles: %w", err)
	}
	defer rows.Close()

	roles := make([]RoleInfo, 0)
	for rows.Next() {
		var r RoleInfo
		var droppable bool
		if err := rows.Scan(&r.Name, &r.Login, &r.Superuser, &r.CreateDB, &r.CreateRole, &r.ConnLimit, &droppable); err != nil {
			return nil, fmt.Errorf("scan role: %w", err)
		}
		// A role the platform holds is not the customer's to list, and so not theirs to drop; the logins the customer
		// holds (pgroles.CustomerHeldRoles) stay listed (EXC-1070, EXC-1079).
		if pgroles.IsReserved(r.Name) && !slices.Contains(pgroles.CustomerHeldRoles(), r.Name) {
			continue
		}
		r.Protected = !droppable || pgroles.IsReserved(r.Name)
		roles = append(roles, r)
	}
	return roles, rows.Err()
}

// ErrProtectedRole refuses a role the platform holds or reserves.
var ErrProtectedRole = errors.New("this role belongs to the platform")

// CreateRole creates one of the project's own roles through
// excalibase.create_role: Studio runs as excalibase_app, which has
// no CREATEROLE on any major, and the function makes the role the owner's.
// The password travels as its SCRAM verifier, a bind parameter, so the
// plaintext never reaches the database.
func (i *Introspector) CreateRole(ctx context.Context, db *sql.DB, req CreateRoleRequest) error {
	if err := checkNameLength("role", req.Name); err != nil {
		return err
	}
	if pgroles.IsReserved(req.Name) {
		return fmt.Errorf("cannot create role %q: %w", req.Name, ErrProtectedRole)
	}
	var verifier *string
	if req.Password != nil {
		hashed, err := pgscram.Verifier(*req.Password)
		if err != nil {
			return fmt.Errorf("hash password: %w", err)
		}
		verifier = &hashed
	}
	if _, err := db.ExecContext(ctx, "SELECT /* excalibase:platform */ excalibase.create_role($1, $2, $3)", req.Name, verifier, req.Login); err != nil {
		return fmt.Errorf("create role: %w", err)
	}
	return nil
}

// SetRolePassword gives one of the project's own roles a new password through
// excalibase.alter_role_password, which refuses any role the owner did not
// create. Like CreateRole it sends the SCRAM verifier, never the password.
func (i *Introspector) SetRolePassword(ctx context.Context, db *sql.DB, name, password string) error {
	if err := checkNameLength("role", name); err != nil {
		return err
	}
	if pgroles.IsReserved(name) {
		return fmt.Errorf("cannot set the password of role %q: %w", name, ErrProtectedRole)
	}
	verifier, err := pgscram.Verifier(password)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	if _, err := db.ExecContext(ctx, "SELECT /* excalibase:platform */ excalibase.alter_role_password($1, $2)", name, verifier); err != nil {
		return fmt.Errorf("set role password: %w", err)
	}
	return nil
}

// DropRole drops one of the project's own roles through excalibase.drop_role,
// which refuses any role the owner did not create, Mongo users included.
func (i *Introspector) DropRole(ctx context.Context, db *sql.DB, name string) error {
	if pgroles.IsReserved(name) {
		return fmt.Errorf("cannot drop role %q: %w", name, ErrProtectedRole)
	}
	if _, err := db.ExecContext(ctx, "SELECT /* excalibase:platform */ excalibase.drop_role($1)", name); err != nil {
		return fmt.Errorf("drop role: %w", err)
	}
	return nil
}

// droppable is what drop_role asks of a role the owner created: the owner, never a superuser, administers it.
const rolesQuery = `SELECT /* excalibase:platform */ rolname, rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolconnlimit,
  EXISTS (SELECT 1 FROM pg_auth_members m JOIN pg_roles o ON o.oid = m.member
          WHERE m.roleid = pg_roles.oid AND m.admin_option AND NOT o.rolsuper) AS droppable
FROM pg_roles
WHERE rolname NOT LIKE 'pg_%'
ORDER BY rolname`
