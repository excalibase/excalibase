//go:build live

package service

import (
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1219 on CloudNativePG with the pinned backup plugin: the same count as
// on a single host, plus the parameter's reload and the recovery to a named
// restore point.
//
// Run with: go test ./internal/service/ -tags=live -run TestLiveAFailedInPlaceRestoreKeepsTheRows -v -count=1 -timeout 60m
func TestLiveAFailedInPlaceRestoreKeepsTheRows(t *testing.T) {
	lab := &backupLab{documentDBLab: startDocumentDBLab(t), suffix: randomHex(t, 3)}
	lab.sourceID = "wstop" + lab.suffix
	lab.installBackupStack(t)
	lab.provisionSource(t)
	lab.psql(t, lab.sourceID, "CREATE TABLE written (id int PRIMARY KEY); GRANT ALL ON written TO "+lab.source.Username+";")

	// The same project, on record as the restore reads it.
	world, restorer := newInPlaceWorld(t, lab.source)
	lab.adapter.SetInstanceStore(world.instances)
	pod := func() string { return lab.sourceID + "-postgres-1" }
	exec := func(user, password, sql string) (string, error) {
		return lab.client.ExecInPod(lab.ctx, lab.source.Namespace, pod(), "postgres", []string{"env", "PGPASSWORD=" + password,
			"psql", "-h", "127.0.0.1", "-U", user, "-d", "app", "-tAqX", "-v", "ON_ERROR_STOP=1", "-c", sql})
	}
	run := restoreRun{cluster: lab.adapter, project: &domain.DatabaseInstance{ProjectID: lab.sourceID}}
	run.container = pod
	run.insert = func(_ string, id int) error {
		out, err := exec(lab.source.Username, lab.source.Password, fmt.Sprintf("INSERT INTO written VALUES (%d)", id))
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(out))
		}
		return nil
	}
	run.stored = func(string) map[int]bool {
		return storedIDs(lab.psql(t, lab.sourceID, "SELECT id FROM written"))
	}
	runFailedRestore(lab.ctx, t, world, restorer, run)

	if open := lab.psql(t, lab.sourceID, hbaOpenSQL); strings.TrimSpace(open) != "t" {
		t.Errorf("the database is still closed after the restore: %q", open)
	}
}
