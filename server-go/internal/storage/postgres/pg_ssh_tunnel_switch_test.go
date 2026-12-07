//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestSSHTunnelSwitchDefaultsToOff(t *testing.T) {
	store := testStore(t)
	got, err := store.GetSSHTunnelSwitch(context.Background(), "tun-never-set")
	if err != nil {
		t.Fatalf("GetSSHTunnelSwitch: %v", err)
	}
	if got.ProjectID != "tun-never-set" || got.Enabled || got.IgnoresAllowList || got.UpdatedBy != "" || got.UpdatedAt != nil {
		t.Fatalf("got %+v", got)
	}
}

func TestSSHTunnelSwitchRoundTripsAndReportsThePreviousState(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	before := time.Now().Add(-time.Minute)
	previous, saved, err := store.SetSSHTunnelSwitch(ctx, "tun-a", domain.SSHTunnelSwitch{Enabled: true}, "user-1")
	if err != nil {
		t.Fatalf("turn on: %v", err)
	}
	if previous.Enabled || previous.IgnoresAllowList || !saved.Enabled || saved.IgnoresAllowList ||
		saved.UpdatedBy != "user-1" || saved.UpdatedAt == nil || saved.UpdatedAt.Before(before) || saved.ProjectID != "tun-a" {
		t.Fatalf("previous %+v, saved %+v", previous, saved)
	}
	previous, saved, err = store.SetSSHTunnelSwitch(ctx, "tun-a", domain.SSHTunnelSwitch{Enabled: true, IgnoresAllowList: true}, "user-2")
	if err != nil || !previous.Enabled || previous.IgnoresAllowList || !saved.IgnoresAllowList || saved.UpdatedBy != "user-2" {
		t.Fatalf("previous %+v, saved %+v, %v", previous, saved, err)
	}
	got, err := store.GetSSHTunnelSwitch(ctx, "tun-a")
	if err != nil || !got.Enabled || !got.IgnoresAllowList || got.UpdatedBy != "user-2" || got.UpdatedAt == nil {
		t.Fatalf("read back %+v, %v", got, err)
	}
	previous, saved, err = store.SetSSHTunnelSwitch(ctx, "tun-a", domain.SSHTunnelSwitch{}, "user-1")
	if err != nil || !previous.Enabled || !previous.IgnoresAllowList || saved.Enabled || saved.IgnoresAllowList {
		t.Fatalf("turn off: previous %+v, saved %+v, %v", previous, saved, err)
	}
	other, err := store.GetSSHTunnelSwitch(ctx, "tun-b")
	if err != nil || other.Enabled || other.UpdatedAt != nil {
		t.Fatalf("another project is untouched: %+v, %v", other, err)
	}
}

// "Ignore the allow-list" exists only on a switch that is on, so turning
// tunnels back on later never brings an old exception with it.
func TestSSHTunnelSwitchRefusesIgnoringTheAllowListWhileOff(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, _, err := store.SetSSHTunnelSwitch(ctx, "tun-c", domain.SSHTunnelSwitch{IgnoresAllowList: true}, "user-1"); err == nil {
		t.Fatal("stored an exception on a switch that is off")
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO project_ssh_tunnel (project_id, enabled, tunnel_ignores_allow_list, updated_by) VALUES ('tun-c', FALSE, TRUE, 'x')`); err == nil {
		t.Fatal("the table itself accepted an exception on a switch that is off")
	}
	if _, _, err := store.SetSSHTunnelSwitch(ctx, "tun-c", domain.SSHTunnelSwitch{Enabled: true}, ""); err == nil {
		t.Fatal("stored a change with nobody named as its author")
	}
	if _, _, err := store.SetSSHTunnelSwitch(ctx, "", domain.SSHTunnelSwitch{Enabled: true}, "user-1"); err == nil {
		t.Fatal("stored a switch for no project")
	}
	if got, err := store.GetSSHTunnelSwitch(ctx, "tun-c"); err != nil || got.Enabled || got.UpdatedAt != nil {
		t.Fatalf("a refused change left %+v, %v", got, err)
	}
}

func TestSSHTunnelSwitchColumnsDefaultToOff(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	mustExec(t, store, `INSERT INTO project_ssh_tunnel (project_id) VALUES ('tun-d')`)
	got, err := store.GetSSHTunnelSwitch(ctx, "tun-d")
	if err != nil || got.Enabled || got.IgnoresAllowList {
		t.Fatalf("a bare row reads %+v, %v", got, err)
	}
}

func TestDeletingAProjectRemovesItsSSHTunnelSwitch(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	for _, project := range []string{"tun-del", "tun-keep"} {
		if _, _, err := store.SetSSHTunnelSwitch(ctx, project, domain.SSHTunnelSwitch{Enabled: true}, "user-1"); err != nil {
			t.Fatalf("set %s: %v", project, err)
		}
	}
	if err := store.Delete("tun-del"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got, _ := store.GetSSHTunnelSwitch(ctx, "tun-del"); got.Enabled || got.UpdatedAt != nil {
		t.Fatalf("the deleted project's switch is still %+v", got)
	}
	if got, _ := store.GetSSHTunnelSwitch(ctx, "tun-keep"); !got.Enabled {
		t.Fatal("another project's switch was removed")
	}
}

// The previous state a change reports is what was really there, also when
// another change was still in flight: the second writer waits for the first
// and names the first's result, whether or not the row existed before.
func TestSSHTunnelSwitchPreviousStateIsTrueUnderConcurrentChanges(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, _, err := store.SetSSHTunnelSwitch(ctx, "tun-race-existing", domain.SSHTunnelSwitch{}, "user-0"); err != nil {
		t.Fatalf("seed: %v", err)
	}
	for _, project := range []string{"tun-race-existing", "tun-race-new"} {
		secondWriterSeesTheFirst(t, store, project)
	}
}

// secondWriterSeesTheFirst holds one change open, starts another, and checks
// that the other waited and names the first's result as what it replaced.
func secondWriterSeesTheFirst(t *testing.T, store *Store, project string) {
	t.Helper()
	ctx := context.Background()
	first, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("%s: begin: %v", project, err)
	}
	// The first writer takes the row lock the way a change does and has not written yet: only the
	// lock, not an uncommitted write, can make the second writer wait before it reads.
	if _, err := lockSSHTunnelSwitch(ctx, first, project); err != nil {
		t.Fatalf("%s: first writer: %v", project, err)
	}
	type result struct {
		previous domain.SSHTunnelSwitch
		err      error
	}
	second := make(chan result, 1)
	go func() {
		previous, _, err := store.SetSSHTunnelSwitch(ctx, project, domain.SSHTunnelSwitch{}, "user-2")
		second <- result{previous, err}
	}()
	select {
	case got := <-second:
		_ = first.Rollback()
		t.Fatalf("%s: the second writer did not wait for the first: %+v", project, got)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := first.ExecContext(ctx, `UPDATE project_ssh_tunnel SET enabled = TRUE, tunnel_ignores_allow_list = TRUE, updated_by = 'user-1' WHERE project_id = $1`, project); err != nil {
		t.Fatalf("%s: first writer's change: %v", project, err)
	}
	if err := first.Commit(); err != nil {
		t.Fatalf("%s: commit: %v", project, err)
	}
	select {
	case got := <-second:
		if got.err != nil || !got.previous.Enabled || !got.previous.IgnoresAllowList {
			t.Fatalf("%s: the second writer reported previous %+v, %v; the first had turned both on", project, got.previous, got.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: the second writer never finished", project)
	}
	if saved, err := store.GetSSHTunnelSwitch(ctx, project); err != nil || saved.Enabled || saved.UpdatedBy != "user-2" {
		t.Fatalf("%s: final state %+v, %v", project, saved, err)
	}
}

// A change that is refused leaves no row behind, not even a bare one.
func TestSSHTunnelSwitchARefusedChangeLeavesNoRow(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if _, _, err := store.SetSSHTunnelSwitch(ctx, "tun-refused", domain.SSHTunnelSwitch{IgnoresAllowList: true}, "user-1"); err == nil {
		t.Fatal("stored")
	}
	var rows int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM project_ssh_tunnel WHERE project_id = 'tun-refused'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows = %d, %v", rows, err)
	}
}
