package postgres

import (
	"strings"
	"testing"
)

// The three statements are written out whole, so each has the question whether a job was taken back in words of its own. They are
// the same words, once in each.
func TestEveryStatementAsksAlikeWhetherAJobWasTakenBack(t *testing.T) {
	for name, statement := range map[string]string{"the staff's page": queueJobs, "a new job": startRoute, "more for an open job": changeRoute} {
		if n := strings.Count(statement, takenBack); n != 1 {
			t.Errorf("%s holds the question %d times, want once", name, n)
		}
	}
}
