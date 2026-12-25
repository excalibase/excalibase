package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// EXC-1293: a DocumentDB project's Mongo users are roles in its database, so a restore brings back the users and
// passwords of its point in time. The vault's records are what counts, and the database is made to match them.

// reapplyMongoUsers drops the customer's users not on record and gives each login on record, the platform's own
// included, its password and access. It fails, leaving the project closed, when a record cannot be read.
func (s *ProvisioningService) reapplyMongoUsers(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !inst.DocumentDB {
		return nil
	}
	if err := s.mongoUsersAvailable(); err != nil {
		return err
	}
	users, passwords, err := s.recordedMongoLogins(inst.ProjectID)
	if err != nil {
		return err
	}
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return err
	}
	statements := []string{dropUnfiledMongoUsersSQL(users)}
	for _, user := range users {
		verifier, err := newScramVerifier(passwords[user.Username])
		if err != nil {
			return fmt.Errorf("hash a Mongo user's password: %w", err)
		}
		statements = append(statements, setMongoUserSQL(user.Username, verifier, user.Role))
	}
	out, err := s.mongoUserSQL(ctx, inst, primary, strings.Join(append(statements, listMongoUsersSQL), ";\n"))
	if err != nil {
		return fmt.Errorf("set the Mongo users of %s: %w", inst.ProjectID, err)
	}
	members := mongoUserLines(out)
	for _, user := range users {
		// A name that belongs to an ordinary role was left alone above, and gets no peer line either.
		if inst.DeploymentMode != domain.ModeDocker && !members[user.Username] {
			log.Printf("WARN: restore of %s: %s is on record but is not a Mongo user in the database, left as it is", inst.ProjectID, user.Username)
			continue
		}
		if err := s.mapMongoUser(ctx, inst, primary, user.Username); err != nil {
			return fmt.Errorf("map Mongo user %s in %s: %w", user.Username, inst.ProjectID, err)
		}
	}
	return nil
}

// checkMongoRecords reports whether the Mongo users on record can be read.
func (s *ProvisioningService) checkMongoRecords(inst *domain.DatabaseInstance) error {
	if !inst.DocumentDB {
		return nil
	}
	if err := s.mongoUsersAvailable(); err != nil {
		return err
	}
	_, _, err := s.recordedMongoLogins(inst.ProjectID)
	return err
}

// recordedMongoLogins is every login of the Mongo users group that has a record: the customer's users, then the
// document browser's and the engine's, each filed beside the platform's credentials.
func (s *ProvisioningService) recordedMongoLogins(projectID string) ([]MongoUser, map[string]string, error) {
	users, passwords, err := s.filedMongoLogins(projectID)
	if err != nil {
		return nil, nil, err
	}
	browser, err := s.vault.Get(docBrowserVaultPath(projectID))
	switch {
	case errors.Is(err, vault.ErrNotFound):
	case err != nil:
		return nil, nil, fmt.Errorf("read the document browser login of %s: %w", projectID, err)
	case browser[recordPasswordKey] == "":
		return nil, nil, errors.New("the document browser login's record is not complete")
	default:
		users = append(users, MongoUser{Username: DocBrowserLogin, Role: MongoRoleReadWrite})
		passwords[DocBrowserLogin] = browser[recordPasswordKey]
	}
	engine, err := s.filedDocumentRecord(projectID)
	if err != nil {
		return nil, nil, err
	}
	// A record that holds no login to keep is left to the sync, which makes a new one.
	if documentRecordUsable(engine) {
		users = append(users, MongoUser{Username: domain.DocumentEngineLogin, Role: MongoRoleReadWrite})
		passwords[domain.DocumentEngineLogin] = engine[recordPasswordKey]
	}
	return users, passwords, nil
}

// listMongoUsersSQL prints every Mongo user the database holds.
const mongoUserLinePrefix = "mongo:"

var listMongoUsersSQL = "SELECT '" + mongoUserLinePrefix + "' || u.rolname FROM pg_auth_members m " +
	"JOIN pg_roles u ON u.oid = m.member JOIN pg_roles g ON g.oid = m.roleid " +
	"WHERE g.rolname = '" + config.DocumentDBMongoUsersGroup + "' AND NOT u.rolsuper"

func mongoUserLines(out string) map[string]bool {
	users := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		if name, found := strings.CutPrefix(strings.TrimSpace(line), mongoUserLinePrefix); found {
			users[name] = true
		}
	}
	return users
}

// customerMongoNameSQL is ValidateMongoUsername for a role already in the database. The customer's create path
// takes only such names, and every login the platform makes in the users group has a reserved one.
func customerMongoNameSQL(column string) string {
	quoted := func(names []string) string {
		literals := make([]string, 0, len(names))
		for _, name := range names {
			literals = append(literals, sqlTextLiteral(name))
		}
		return "ARRAY[" + strings.Join(literals, ", ") + "]::text[]"
	}
	return column + " ~ " + sqlTextLiteral(mongoUsernamePattern.String()) +
		" AND lower(" + column + ") <> ALL (" + quoted(append(pgroles.ReservedNames(), mongoOnlyReservedUsernames...)) + ")" +
		" AND NOT EXISTS (SELECT 1 FROM unnest(" + quoted(pgroles.ReservedPrefixes()) + ") AS p(prefix) WHERE starts_with(lower(" + column + "), p.prefix))"
}

// filedMongoLogins is every Mongo user on record with its password. A record that is not whole fails the read.
func (s *ProvisioningService) filedMongoLogins(projectID string) ([]MongoUser, map[string]string, error) {
	users, err := s.filedMongoUsers(projectID)
	if err != nil {
		return nil, nil, err
	}
	passwords := map[string]string{}
	for _, user := range users {
		record, err := s.filedMongoUser(projectID, user.Username)
		if err != nil {
			return nil, nil, err
		}
		if record["password"] == "" || user.Role.Validate() != nil || ValidateMongoUsername(user.Username) != nil {
			return nil, nil, errors.New("a Mongo user's record is not complete")
		}
		passwords[user.Username] = record["password"]
	}
	return users, passwords, nil
}

// dropUnfiledMongoUsersSQL removes the customer's Mongo users that are not among users.
func dropUnfiledMongoUsersSQL(users []MongoUser) string {
	kept := make([]string, 0, len(users))
	for _, user := range users {
		kept = append(kept, sqlTextLiteral(user.Username))
	}
	return "DO $$ DECLARE n text; BEGIN FOR n IN SELECT u.rolname FROM pg_auth_members m " +
		"JOIN pg_roles u ON u.oid = m.member JOIN pg_roles g ON g.oid = m.roleid " +
		"WHERE g.rolname = '" + config.DocumentDBMongoUsersGroup + "' AND NOT u.rolsuper " +
		"AND " + customerMongoNameSQL("u.rolname") + " " +
		"AND u.rolname <> ALL (ARRAY[" + strings.Join(kept, ", ") + "]::text[]) LOOP " +
		dropMongoUserBody + " END LOOP; END $$"
}

// setMongoUserSQL makes the role if the database lacks it, and sets its password and exactly its access. A role of
// this name that is not a Mongo user is someone else's and is left as it is.
func setMongoUserSQL(username, verifier string, role MongoUserRole) string {
	var b strings.Builder
	b.WriteString("IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = n) THEN " +
		"EXECUTE format('CREATE ROLE %I WITH LOGIN', n); " +
		"EXECUTE format('GRANT %I TO %I', '" + config.DocumentDBMongoUsersGroup + "', n); END IF; ")
	b.WriteString("IF NOT " + isMongoUserSQL + " THEN RETURN; END IF; ")
	b.WriteString("EXECUTE format('ALTER ROLE %I WITH PASSWORD %L', n, " + sqlTextLiteral(verifier) + "); ")
	wanted := role.documentDBGrants()
	for _, other := range append(MongoRoleReadWrite.documentDBGrants(), MongoRoleRead.documentDBGrants()...) {
		b.WriteString("EXECUTE format('REVOKE %I FROM %I', '" + other + "', n); ")
	}
	for _, grant := range wanted {
		b.WriteString("EXECUTE format('GRANT %I TO %I', '" + grant + "', n); ")
	}
	b.WriteString(raiseWithoutContext)
	return strings.TrimSuffix(mongoUserBlock(username, b.String()), ";")
}
