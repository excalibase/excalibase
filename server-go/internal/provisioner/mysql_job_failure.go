package provisioner

import "strings"

// failureClasses names what a backup or restore run can be told apart by. The
// run's own log is the customer's: only these fixed words leave it.
var failureClasses = []struct{ sign, class string }{
	{"no space left", "no space left"},
	{"access denied", "access denied"},
	{"accessdenied", "access denied"},
	{"duplicate entry", "duplicate key"},
	{"nosuchkey", "backup file missing"},
	{"nosuchbucket", "backup file missing"},
	{"connection refused", "connection failed"},
	{"i/o timeout", "connection failed"},
	{"can't connect", "connection failed"},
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
