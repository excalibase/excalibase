//go:build integration || live

package service

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1271 on real engines: a row acknowledged while the rebuilt database was open is in the live database or
// in the copy the restore names to the customer.

// answeredCopy is how the restore's answer names that copy.
var answeredCopy = regexp.MustCompile(`Rows saved while the restored database was being checked are in backup ([A-Za-z0-9._:-]+)`)

// writeToTheRebuilt writes until the new database has acknowledged a row, so the check below never runs empty.
func writeToTheRebuilt(t *testing.T, acked *writerLog, insert func(id int) error) {
	t.Helper()
	before, deadline := len(acked.snapshot()), time.Now().Add(time.Minute)
	for len(acked.snapshot()) == before {
		if time.Now().After(deadline) {
			t.Errorf("the rebuilt database acknowledged no row, so nothing can be checked: %s", acked.refusal())
			return
		}
		acked.write(insert)
		time.Sleep(200 * time.Millisecond)
	}
}

type lateRows struct {
	// ids were acknowledged after the replace; rebuilt counts those from before the way back began.
	ids     []int
	rebuilt int
	log     *writerLog
}

func requireLateRowsKept(ctx context.Context, t *testing.T, world *inPlaceWorld, run restoreRun, answer string, late lateRows) {
	t.Helper()
	if late.rebuilt == 0 {
		t.Fatal("no row was acknowledged after the replace: an empty run proves nothing")
	}
	found := answeredCopy.FindStringSubmatch(answer)
	if found == nil {
		t.Fatalf("the answer names no copy of the rows saved during the check: %s", answer)
	}
	id := strings.TrimRight(found[1], ".")
	source, err := world.instances.FindByProjectID(run.project.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := run.cluster.(interface {
		List(context.Context, *domain.DatabaseInstance) ([]BackupRef, error)
	}).List(ctx, source)
	if err != nil || !slices.ContainsFunc(listed, func(b BackupRef) bool { return b.ID == id }) {
		t.Fatalf("the named copy %s is not in the backups list: %v", id, err)
	}
	// Read the live database first: opening the copy takes a while and changes nothing there.
	live := run.stored(run.container())
	copied := run.stored(run.openCopy(ctx, source, id))
	onlyCopy := 0
	for _, row := range late.ids {
		switch {
		case live[row]:
		case copied[row]:
			onlyCopy++
		default:
			t.Errorf("row %d, acknowledged at %s, is in neither the live database nor the copy %s", row, late.log.when(row), id)
		}
	}
	t.Logf("after the replace: acknowledged %d (%d by the rebuilt database), only in the copy %d, copy %s",
		len(late.ids), late.rebuilt, onlyCopy, id)
}

// after is the acknowledged ids that are not among earlier.
func after(all, earlier []int) []int {
	return slices.DeleteFunc(slices.Clone(all), func(id int) bool { return slices.Contains(earlier, id) })
}
