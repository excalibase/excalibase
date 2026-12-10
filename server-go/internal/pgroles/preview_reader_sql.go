package pgroles

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// PreviewReaderPrefix starts the name of every login a pull request preview reads the database with (EXC-660).
// It is a reserved prefix, so a project's owner can neither create nor drop such a role.
const PreviewReaderPrefix = "excalibase_preview_"

// previewReaderConnections bounds one preview's sessions, so a runaway preview cannot use the server's slots.
const previewReaderConnections = 5

const (
	verifierPlaceholder = "{{VERIFIER}}"
	readerPlaceholder   = "{{READER}}"
)

var previewIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// ErrBadPreviewID refuses a preview id that is not a lowercase UUID, which no role name is made of.
var ErrBadPreviewID = errors.New("a preview's id is a lowercase UUID")

// PreviewReaderRole is the login of the preview with that id.
func PreviewReaderRole(previewID string) (string, error) {
	if !previewIDPattern.MatchString(previewID) {
		return "", ErrBadPreviewID
	}
	return PreviewReaderPrefix + strings.ReplaceAll(previewID, "-", ""), nil
}

// PreviewReaderRoleSQL creates the preview's login, or resets its password, as a member of the reader: it reads what
// the reader reads and nothing else. Its sessions start read-only, a ceiling on its sessions applies, and the DDL
// trigger the reader has refuses it any change to the schema. The reader must exist.
//
// verifier is the SCRAM verifier of the login's password, never the password.
func PreviewReaderRoleSQL(role, verifier string) string {
	return strings.NewReplacer(
		"{{ROLE}}", textLiteral(role),
		verifierPlaceholder, textLiteral(verifier),
		readerPlaceholder, quoteLiteral(ReaderRole),
		"{{CONNECTIONS}}", strconv.Itoa(previewReaderConnections),
		"{{DDL_FUNCTION}}", readerDDLFunction,
	).Replace(previewReaderTemplate + readerDDLFunctionSQL)
}

// PreviewReaderRevokeSQL ends the preview's login: its sessions are cut and the role is dropped, so a password a
// preview kept stops working at once. A role that is not there is the goal already met.
func PreviewReaderRevokeSQL(role string) string {
	return strings.ReplaceAll(`
DO $excalibase_preview_revoke$
DECLARE
  preview_role CONSTANT text := {{ROLE}};
BEGIN
  IF to_regrole(preview_role) IS NULL THEN
    RETURN;
  END IF;
  EXECUTE format('ALTER ROLE %I NOLOGIN', preview_role);
  PERFORM pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = preview_role;
  EXECUTE format('DROP OWNED BY %I', preview_role);
  EXECUTE format('DROP ROLE %I', preview_role);
END
$excalibase_preview_revoke$;
`, "{{ROLE}}", textLiteral(role))
}

// previewKeptRoles are the logins of the previews with the kept ids.
func previewKeptRoles(keepIDs []string) ([]string, error) {
	kept := make([]string, 0, len(keepIDs))
	for _, id := range keepIDs {
		role, err := PreviewReaderRole(id)
		if err != nil {
			return nil, err
		}
		kept = append(kept, role)
	}
	return kept, nil
}

// PreviewReaderLockSQL closes every preview login except those of the previews with the kept ids and cuts their
// sessions. Roles are cluster-wide, so it runs in any database and cannot be stopped by what a login owns; the purge,
// which can be, follows it.
func PreviewReaderLockSQL(keepIDs []string) (string, error) {
	kept, err := previewKeptRoles(keepIDs)
	if err != nil {
		return "", err
	}
	return strings.NewReplacer("{{KEPT}}", textArray(kept), "{{PREFIX}}", quoteLiteral(`excalibase\_preview\_%`)).Replace(`
DO $excalibase_preview_lock$
DECLARE
  preview_role text;
BEGIN
  FOR preview_role IN SELECT rolname FROM pg_roles WHERE rolname LIKE {{PREFIX}} AND rolname <> ALL ({{KEPT}}) LOOP
    EXECUTE format('ALTER ROLE %I NOLOGIN', preview_role);
    PERFORM pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = preview_role;
  END LOOP;
END
$excalibase_preview_lock$;
`), nil
}

// PreviewReaderPurgeSQL ends every preview login except those of the previews with the kept ids: a database brought
// back from a backup holds the logins that existed then, and a password a preview's code saw must not outlive the
// preview that held it. Sessions are cut and the roles dropped, as in the revoke. It must run in the project's
// database: DROP OWNED clears only the objects of the database it runs in, and a role that still owns one cannot be dropped.
func PreviewReaderPurgeSQL(keepIDs []string) (string, error) {
	kept, err := previewKeptRoles(keepIDs)
	if err != nil {
		return "", err
	}
	return strings.NewReplacer("{{KEPT}}", textArray(kept), "{{PREFIX}}", quoteLiteral(`excalibase\_preview\_%`)).Replace(`
DO $excalibase_preview_purge$
DECLARE
  preview_role text;
BEGIN
  FOR preview_role IN SELECT rolname FROM pg_roles WHERE rolname LIKE {{PREFIX}} AND rolname <> ALL ({{KEPT}}) LOOP
    EXECUTE format('ALTER ROLE %I NOLOGIN', preview_role);
    PERFORM pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = preview_role;
    EXECUTE format('DROP OWNED BY %I', preview_role);
    EXECUTE format('DROP ROLE %I', preview_role);
  END LOOP;
END
$excalibase_preview_purge$;
`), nil
}

// PreviewReaderPurgeAllSQL ends every preview login: a project restored from another's backup has no previews, so the
// logins it brought have no owner.
func PreviewReaderPurgeAllSQL() string {
	sql, _ := PreviewReaderPurgeSQL(nil) // no id to refuse
	return sql
}

const previewReaderTemplate = `
DO $excalibase_preview_role$
DECLARE
  preview_role CONSTANT text := {{ROLE}};
  reader_role CONSTANT text := {{READER}};
BEGIN
  IF to_regrole(reader_role) IS NULL THEN
    RAISE EXCEPTION 'the project has no read-only login' USING ERRCODE = 'undefined_object';
  END IF;
  IF to_regrole(preview_role) IS NULL THEN
    EXECUTE format('CREATE ROLE %I WITH LOGIN PASSWORD %L', preview_role, {{VERIFIER}});
  ELSE
    EXECUTE format('ALTER ROLE %I WITH LOGIN PASSWORD %L', preview_role, {{VERIFIER}});
  END IF;
  EXECUTE format('ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE INHERIT NOREPLICATION NOBYPASSRLS CONNECTION LIMIT {{CONNECTIONS}}', preview_role);
  EXECUTE format('ALTER ROLE %I SET default_transaction_read_only = on', preview_role);
  EXECUTE format('REVOKE %I FROM %I', reader_role, preview_role);
  IF current_setting('server_version_num')::int >= 160000 THEN
    EXECUTE format('GRANT %I TO %I WITH INHERIT TRUE, SET FALSE', reader_role, preview_role);
  ELSE
    EXECUTE format('GRANT %I TO %I', reader_role, preview_role);
  END IF;
-- Raised again without its context, which quotes the statement and so the verifier.
EXCEPTION WHEN OTHERS OR query_canceled THEN
  RAISE EXCEPTION USING ERRCODE = SQLSTATE, MESSAGE = SQLERRM;
END
$excalibase_preview_role$;
`
