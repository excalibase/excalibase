package provisioner

import (
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const mysqlTimeLayout = "2006-01-02 15:04:05.000000"

const apiKeysTable = "api_keys"

// mysqlClockMargin allows for the platform's clock and the database's differing.
const mysqlClockMargin = 30 * time.Second

// MySQLKeyRevokesSQL revokes the keys on record that a restored database holds as live, names each on a
// "revoked:<number>" line, and moves the key counter past highest (EXC-1292). Every key made before copiedAt,
// when set, is revoked too. Times are UTC, as the server keeps them.
func MySQLKeyRevokesSQL(revoked []domain.RevokedAPIKey, highest int64, copiedAt time.Time) string {
	var wanted []string
	for _, key := range revoked {
		// The time condition spares a later key that was given the same number.
		wanted = append(wanted, fmt.Sprintf("(id = %d AND created_at <= '%s')", key.KeyID, key.RevokedAt.Add(mysqlClockMargin).UTC().Format(mysqlTimeLayout)))
	}
	if !copiedAt.IsZero() {
		wanted = append(wanted, fmt.Sprintf("created_at < '%s'", copiedAt.UTC().Format(mysqlTimeLayout)))
	}
	var sql strings.Builder
	if len(wanted) > 0 {
		live := " WHERE revoked_at IS NULL AND (" + strings.Join(wanted, " OR ") + ")"
		sql.WriteString(mysqlIfAuthTable(apiKeysTable, "SELECT CONCAT('revoked:', id) FROM `auth`.`api_keys`"+live))
		sql.WriteString(mysqlIfAuthTable(apiKeysTable, "UPDATE `auth`.`api_keys` SET revoked_at = UTC_TIMESTAMP(6)"+live))
	}
	if highest > 0 {
		sql.WriteString(mysqlIfAuthTable(apiKeysTable, fmt.Sprintf("ALTER TABLE `auth`.`api_keys` AUTO_INCREMENT = %d", highest+1)))
	}
	return sql.String()
}
