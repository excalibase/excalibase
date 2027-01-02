package postgres

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// The four statements are written out whole, so each has the question whether a job was taken back in words of its own. They are
// the same words, once in each.
func TestEveryStatementAsksAlikeWhetherAJobWasTakenBack(t *testing.T) {
	for name, statement := range map[string]string{"the staff's page": queueJobs, "a new job": startRoute, "more for an open job": changeRoute, "a delete": refusesDelete} {
		if n := strings.Count(statement, takenBack); n != 1 {
			t.Errorf("%s holds the question %d times, want once", name, n)
		}
	}
}

// Two of them leave a restore alone, by its name.
func TestBothStatementsNameTheRestoreAsTheQueueDoes(t *testing.T) {
	for statement, words := range map[string]string{startRoute: "due_work.route <> '" + storage.RestoreRoute + "'", refusesDelete: "route = '" + storage.RestoreRoute + "'"} {
		if strings.Count(statement, words) != 1 {
			t.Errorf("%q is not in %s", words, statement)
		}
	}
}
