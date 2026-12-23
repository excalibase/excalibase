package provisioner

import "strings"

const (
	classAccessDenied = "access denied"
	classBackupGone   = "backup file missing"
	classNoConnection = "connection failed"
)

// failureClasses names what a backup or restore run can be told apart by. The
// run's own log is the customer's: only these fixed words leave it.
var failureClasses = []struct{ sign, class string }{
	{"no space left", "no space left"},
	{"access denied", classAccessDenied},
	{"accessdenied", classAccessDenied},
	{"duplicate entry", "duplicate key"},
	{"nosuchkey", classBackupGone},
	{"nosuchbucket", classBackupGone},
	{"connection refused", classNoConnection},
	{"i/o timeout", classNoConnection},
	{"can't connect", classNoConnection},
	{"out of memory", "out of memory"},
}

func failureClass(tail string) string {
	lower := strings.ToLower(tail)
	for _, known := range failureClasses {
		if strings.Contains(lower, known.sign) {
			return known.class
		}
	}
	return "unknown"
}
