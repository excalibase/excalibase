package domain

import (
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
)

// lockStepPrefixes start the failures of taking the migration lock, before which no statement of the script ran.
var lockStepPrefixes = []string{"open migration lock connection: ", "set migration lock wait: ", "take migration lock: "}

// connectionText is a driver's report of its own connection, which names addresses or certificate hosts.
var connectionText = regexp.MustCompile(`\b(dial|read|write) (tcp|udp|unix)\b|\blookup \S+( on \S+)?: |\b(x509|tls): `)

// databasePrefix marks the database's own words. About a statement they are the customer's answer and stay; the
// refusal of a login is the exception, as it names the platform's address and login.
const (
	databasePrefix  = "pq: "
	loginRuleInText = "pg_hba.conf"
)

// MigrationFailureText is a stored migration failure as a customer reads it: rows kept before EXC-1070 hold the
// driver's own text. The server log had that text when it happened.
func MigrationFailureText(stored string) string {
	for _, prefix := range lockStepPrefixes {
		if strings.HasPrefix(stored, prefix) {
			return dbconn.NotRun
		}
	}
	if strings.Contains(stored, databasePrefix) {
		if strings.Contains(stored, loginRuleInText) {
			return dbconn.Reported
		}
		return stored
	}
	if connectionText.MatchString(stored) {
		return dbconn.Lost
	}
	return stored
}
