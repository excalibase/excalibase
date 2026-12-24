package config

import "testing"

// EXC-1290: a revision that is missing or not a number is unknown, and the platform starts as before.
func TestReleaseRevision(t *testing.T) {
	for value, want := range map[string]int{"7": 7, "": 0, "seven": 0, "-2": 0, "1.5": 0} {
		if got := releaseRevision(value); got != want {
			t.Errorf("releaseRevision(%q) = %d, want %d", value, got, want)
		}
	}
}
