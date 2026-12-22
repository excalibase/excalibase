package schema

import (
	"log"
	"regexp"
)

// MySQL names the client's address in the refusals of a login or a grant: the
// address a customer sees there is the platform's pod, not theirs, so it is
// replaced by '%' (EXC-1084). Only the numbers listed here carry it; the
// definer and account errors (1449, 1396) quote a host the customer wrote
// themselves and stay as they are.
//
// With a user and a host, 'user'@'host':
//
//	1044 ER_DBACCESS_DENIED_ERROR, 1045 ER_ACCESS_DENIED_ERROR,
//	1142 ER_TABLEACCESS_DENIED_ERROR, 1143 ER_COLUMNACCESS_DENIED_ERROR,
//	1370 ER_PROCACCESS_DENIED_ERROR, 1698 ER_ACCESS_DENIED_NO_PASSWORD_ERROR,
//	3118 ER_ACCOUNT_HAS_BEEN_LOCKED.
//
// With a bare host, 'host': 1129 ER_HOST_IS_BLOCKED, 1130 ER_HOST_NOT_PRIVILEGED.
//
// 1227 and 1410 carry no host (checked on MySQL 8.4).
var (
	userAtHost = regexp.MustCompile(`'@'[^']*'`)
	bareHost   = regexp.MustCompile(`^Host '[^']*'`)
)

// ScrubMySQLClientHost hides the client address in a MySQL refusal's text,
// and logs the original once on the platform side. Texts of any other error
// number come back as they are.
func ScrubMySQLClientHost(number uint16, message string) string {
	var scrubbed string
	switch number {
	case 1044, 1045, 1142, 1143, 1370, 1698, 3118:
		scrubbed = userAtHost.ReplaceAllLiteralString(message, `'@'%'`)
	case 1129, 1130:
		scrubbed = bareHost.ReplaceAllLiteralString(message, `Host '%'`)
	default:
		return message
	}
	if scrubbed != message {
		log.Printf("mysql: refusal shown to the customer without its client address (error %d): %s", number, message)
	}
	return scrubbed
}
