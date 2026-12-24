package config

import (
	"os"
	"strconv"
)

// Release is which install and which update of it this process is, as the chart names them; empty and 0 when
// it does not (EXC-1290).
func Release() (install string, revision int) {
	return os.Getenv("EXCALIBASE_RELEASE_ID"), releaseRevision(os.Getenv("EXCALIBASE_RELEASE_REVISION"))
}

// releaseRevision reads the chart's revision; anything that is not a positive number is unknown, never a
// refusal to start.
func releaseRevision(value string) int {
	revision, err := strconv.Atoi(value)
	if err != nil || revision < 0 {
		return 0
	}
	return revision
}
