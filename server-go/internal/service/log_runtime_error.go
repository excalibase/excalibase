package service

import "regexp"

// logsGone is what a reader is told when the source holds only the runtime's report that the log is gone.
const logsGone = "These logs are no longer available."

// runtimeLogError is a whole line in which the container runtime, not the database, says a log cannot be read.
var runtimeLogError = regexp.MustCompile(`(?m)^(?:unable to retrieve container logs for [a-z-]+://[0-9a-f]+` +
	`|failed to try resolving symlinks in path "/var/log/pods/[^\n]*)\r?(?:\n|$)`)
