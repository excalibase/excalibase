package apphost

import "regexp"

// podPrefix is the start of a log line as reports once stored it: the pod's whole name, then the line.
var podPrefix = regexp.MustCompile(`(?m)^[a-z0-9][a-z0-9-]*-[a-z0-9]{8,10}-([a-z0-9]{5}): `)

// nameCopies writes the lines of a stored report as new reports do, naming a copy and not its pod (EXC-1242).
func (r *DeployReport) nameCopies() {
	if r != nil {
		r.LogTail = podPrefix.ReplaceAllString(r.LogTail, "copy-$1: ")
	}
}
