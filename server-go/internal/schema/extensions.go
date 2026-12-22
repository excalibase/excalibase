package schema

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// extensionAllowlist is the set of Postgres extensions a tenant may install.
// Deny-by-default: anything not listed is rejected. dblink / postgres_fdw /
// file_fdw are deliberately excluded — they let a tenant open outbound network
// connections or read server files from inside SQL, which on a flat network
// (EXC-325) becomes a cross-tenant / metadata pivot. plpython3u / plperlu are
// untrusted procedural languages (arbitrary code execution) and are excluded
// for the same reason.
var extensionAllowlist = map[string]bool{
	"uuid-ossp": true, "pgcrypto": true, "citext": true, "pg_trgm": true,
	"btree_gin": true, "btree_gist": true, "hstore": true, "ltree": true,
	"unaccent": true, "postgis": true, "vector": true, "pg_stat_statements": true,
	"tablefunc": true, "intarray": true, "cube": true, "earthdistance": true,
}

// IsExtensionAllowed reports whether an extension may be installed by a tenant.
func IsExtensionAllowed(name string) bool {
	return extensionAllowlist[strings.ToLower(strings.TrimSpace(name))]
}

// platformExtensions are the allowed extensions Postgres does not mark
// trusted, so the customer's login cannot create them: the platform does, as
// the superuser (EXC-1083). The statements are whole and fixed; no input is
// ever put into one. earthdistance is not here: it needs cube first, and its
// functions are unsafe to install where others may create objects.
var platformExtensions = map[string]struct{ create, drop string }{
	"vector":  {"CREATE EXTENSION IF NOT EXISTS vector SCHEMA public;", "DROP EXTENSION IF EXISTS vector"},
	"postgis": {"CREATE EXTENSION IF NOT EXISTS postgis SCHEMA public;", "DROP EXTENSION IF EXISTS postgis"},
}

// IsPlatformExtension reports whether the platform installs and removes name.
func IsPlatformExtension(name string) bool {
	_, ok := platformExtensions[name]
	return ok
}

// PlatformCreateSQL is the statement that installs name, if the platform does.
func PlatformCreateSQL(name string) (string, bool) {
	statements, ok := platformExtensions[name]
	return statements.create, ok
}

// PlatformDropSQL is the statement that removes name, if the platform does.
func PlatformDropSQL(name string, cascade bool) (string, bool) {
	statements, ok := platformExtensions[name]
	if !ok {
		return "", false
	}
	if cascade {
		return statements.drop + " CASCADE;", true
	}
	return statements.drop + ";", true
}

// OfferPlatformExtensions lists the platform's extensions as ones that can be
// enabled; call it only where the platform can install them.
func (i *Introspector) OfferPlatformExtensions() { i.offersPlatformExtensions = true }

// extensionRow is one available extension and what the connected login may do
// with it.
type extensionRow struct {
	info ExtensionInfo
	// direct: the login itself can create it.
	direct bool
	// droppable: the login owns the installed extension.
	droppable bool
	// requiresMet: every extension it needs is installed.
	requiresMet bool
}

// GetExtensions returns what is installed and what can really be enabled.
func (i *Introspector) GetExtensions(ctx context.Context, db *sql.DB) ([]ExtensionInfo, error) {
	rows, err := db.QueryContext(ctx, extensionsQuery)
	if err != nil {
		return nil, fmt.Errorf("query extensions: %w", err)
	}
	defer rows.Close()

	var found []extensionRow
	for rows.Next() {
		var r extensionRow
		e := &r.info
		if err := rows.Scan(&e.Name, &e.InstalledVersion, &e.DefaultVersion, &e.Schema, &e.Comment,
			&r.direct, &r.droppable, &r.requiresMet); err != nil {
			return nil, fmt.Errorf("scan extension: %w", err)
		}
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read extensions: %w", err)
	}
	return offeredExtensions(found, i.offersPlatformExtensions), nil
}

func offeredExtensions(rows []extensionRow, platform bool) []ExtensionInfo {
	exts := make([]ExtensionInfo, 0, len(rows))
	for _, r := range rows {
		e := r.info
		byPlatform := platform && IsPlatformExtension(e.Name)
		if e.InstalledVersion != nil {
			e.CanDisable = r.droppable || byPlatform
		} else if !IsExtensionAllowed(e.Name) || !(byPlatform || r.direct && r.requiresMet) {
			continue
		}
		exts = append(exts, e)
	}
	return exts
}

// CreateExtension installs a PostgreSQL extension.
func (i *Introspector) CreateExtension(ctx context.Context, db *sql.DB, name, extSchema string) error {
	if !IsExtensionAllowed(name) {
		return fmt.Errorf("extension %q is not permitted", name)
	}
	stmt := "CREATE EXTENSION IF NOT EXISTS " + QuoteIdent(name)
	if extSchema != "" {
		stmt += " SCHEMA " + QuoteIdent(extSchema)
	}
	return i.execDDL(ctx, db, "create extension", stmt)
}

// DropExtension removes a PostgreSQL extension.
func (i *Introspector) DropExtension(ctx context.Context, db *sql.DB, name string, cascade bool) error {
	stmt := "DROP EXTENSION " + QuoteIdent(name)
	if cascade {
		stmt += " CASCADE"
	}
	return i.execDDL(ctx, db, "drop extension", stmt)
}

const extensionsQuery = `SELECT /* excalibase:platform */
    a.name,
    e.extversion AS installed_version,
    a.default_version,
    n.nspname AS schema,
    a.comment,
    COALESCE(v.trusted, false) OR current_setting('is_superuser') = 'on' AS direct,
    COALESCE(pg_has_role(e.extowner, 'USAGE'), false) AS droppable,
    NOT EXISTS (
        SELECT 1 FROM unnest(v.requires) AS needed(name)
        WHERE needed.name NOT IN (SELECT extname FROM pg_extension)
    ) AS requires_met
FROM pg_available_extensions a
LEFT JOIN pg_available_extension_versions v ON v.name = a.name AND v.version = a.default_version
LEFT JOIN pg_extension e ON e.extname = a.name
LEFT JOIN pg_namespace n ON n.oid = e.extnamespace
ORDER BY a.name`
