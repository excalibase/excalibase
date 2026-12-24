package config

import "strconv"

// releaseRevision reads the chart's revision; anything that is not a positive number is unknown, never a
// refusal to start.
func releaseRevision(value string) int {
	revision, err := strconv.Atoi(value)
	if err != nil || revision < 0 {
		return 0
	}
	return revision
}
