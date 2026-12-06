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
