package apphost

import (
	"regexp"
	"strings"
)

// logHints read what a failed deploy's log points at (EXC-1624). A log proves nothing about the cause, so the words say
// what was seen and what to check, and they never repeat the log: it can hold an address or a password.
var logHints = []struct {
	pattern *regexp.Regexp
	words   string
}{
	{regexp.MustCompile(`(?i)read-only file ?system|\bEROFS\b`),
		"The app tried to write somewhere that is read-only. Its files are read-only; it can write to /tmp, /var/cache, /var/run, its disk and any VOLUME path its image declares. Point its cache, pid and temporary files there. An image that has to change its own program files when it starts cannot run here. Use another image, or build your own from it that writes those files to /tmp or to its disk."},
	{regexp.MustCompile(`(?i)password authentication failed|access denied for user|\bER_ACCESS_DENIED_ERROR\b|database "[^"]*" does not exist|unknown database`),
		"Its log shows a login to a database that was refused, which may be the reason. Check the user name, the password and the database name in the app's variables."},
	{regexp.MustCompile(`(?i)\bECONNREFUSED\b|\bENOTFOUND\b|\bEAI_AGAIN\b|\bETIMEDOUT\b|connection refused|connect(ion)? (timeout|timed out)|i/o timeout|timeout expired|could not translate host name|name or service not known|temporary failure in name resolution|no such host|can't reach database server`),
		"Its log shows a connection that failed, which may be the reason. If that is its database, check the address and the port in the app's variables and that the database is running. If it is another app of this project, turn on the private network in the project's settings."},
}

// LogHint is the hint for the last line of the log that one is known for, and empty when there is none.
func LogHint(log string) string {
	lines := strings.Split(log, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		for _, hint := range logHints {
			if hint.pattern.MatchString(lines[i]) {
				return hint.words
			}
		}
	}
	return ""
}
