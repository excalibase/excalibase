package dockerapps

import (
	"context"
	"slices"
	"testing"
)

// EXC-660: a preview the Admin let read the project's database is on a network with the database and no other
// preview; the previews' own network never holds the database.

const previewDatabaseNet = "excalibase-net-pd-proj-abc"

func (h *harness) containerID(appID string) string {
	h.t.Helper()
	containers := h.engine.appContainers(appID)
	if len(containers) == 0 {
		h.t.Fatalf("no container of %s", appID)
	}
	return containers[0].id
}

func TestAPreviewWithDatabaseAccessSharesANetworkWithTheDatabaseAlone(t *testing.T) {
	h := newHarness(t, nil)
	preview := previewOf(t, "p1")
	preview.PreviewDatabase = true
	h.rollout(preview, "dep-1")

	database := h.engine.networks[previewDatabaseNet]
	if database == nil || !slices.Contains(database.members, testDB) || !slices.Contains(database.members, h.containerID(preview.ID)) {
		t.Fatalf("the preview cannot reach the database: %+v", database)
	}
	if slices.Contains(h.engine.networks[previewNet].members, testDB) {
		t.Fatalf("the database is on the previews' shared network: %v", h.engine.networks[previewNet].members)
	}
	if containers := h.engine.appContainers(preview.ID); containers[0].config.Labels[labelPreviewDatabase] != "true" {
		t.Fatalf("the container is not marked: %v", containers[0].config.Labels)
	}
}

// A bridge has no port filter: a preview without the setting, of this app or another, must not share a network
// with the database at all.
func TestAPreviewWithoutDatabaseAccessIsNotOnTheDatabaseNetwork(t *testing.T) {
	h := newHarness(t, nil)
	reading, other := previewOf(t, "p1"), previewOf(t, "p2")
	other.Name = "pv-bcdefghijklmnopqrstuvwxyz2"
	reading.PreviewDatabase = true
	h.rollout(reading, "dep-1")
	h.rollout(other, "dep-2")
	database := h.engine.networks[previewDatabaseNet]
	if slices.Contains(database.members, h.containerID(other.ID)) || len(database.members) != 2 {
		t.Fatalf("a preview that may not read the database is on its network: %v", database.members)
	}
}

func TestNoPreviewReadingLeavesNoDatabaseNetwork(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(previewOf(t, "p1"), "dep-1")
	if _, made := h.engine.networks[previewDatabaseNet]; made {
		t.Fatal("a database network was made with no preview that reads it")
	}
}

func TestTheDatabaseNetworkGoesWithItsLastPreviewThatReadsIt(t *testing.T) {
	h := newHarness(t, nil)
	reading, other := previewOf(t, "p1"), previewOf(t, "p2")
	other.Name = "pv-bcdefghijklmnopqrstuvwxyz2"
	reading.PreviewDatabase = true
	h.rollout(reading, "dep-1")
	h.rollout(other, "dep-2")
	if err := h.rt.DeleteAppWorkload(context.Background(), testDB, reading.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, kept := h.engine.networks[previewNet]; !kept {
		t.Fatal("the other preview lost its network")
	}
	if _, kept := h.engine.networks[previewDatabaseNet]; kept {
		t.Fatal("the database network stayed after the last preview that reads it went")
	}
}

func TestReconcileTakesTheDatabaseNetworkDownWhenNoPreviewReadsThrough(t *testing.T) {
	h := newHarness(t, nil)
	preview := previewOf(t, "p1")
	preview.PreviewDatabase = true
	h.rollout(preview, "dep-1")
	if err := h.rt.updateRecord(testProject, preview.ID, func(record *appRecord) error {
		record.PreviewDatabase = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, kept := h.engine.networks[previewDatabaseNet]; kept {
		t.Fatal("the database network stayed")
	}
}

// Turning the setting off takes a running preview off the database now, not at its next deploy.
func TestWithdrawingTheSettingTakesARunningPreviewOffTheDatabaseNow(t *testing.T) {
	h := newHarness(t, nil)
	reading, other := previewOf(t, "p1"), previewOf(t, "p2")
	other.Name = "pv-bcdefghijklmnopqrstuvwxyz2"
	reading.PreviewDatabase, other.PreviewDatabase = true, true
	h.rollout(reading, "dep-1")
	h.rollout(other, "dep-2")
	if err := h.rt.WithdrawPreviewDatabase(context.Background(), testDB, reading.ID, ""); err != nil {
		t.Fatal(err)
	}
	database := h.engine.networks[previewDatabaseNet]
	if database == nil || slices.Contains(database.members, h.containerID(reading.ID)) || !slices.Contains(database.members, h.containerID(other.ID)) {
		t.Fatalf("members %+v", database)
	}
	if err := h.rt.WithdrawPreviewDatabase(context.Background(), testDB, other.ID, ""); err != nil {
		t.Fatal(err)
	}
	if _, kept := h.engine.networks[previewDatabaseNet]; kept {
		t.Fatal("the database network stayed with no preview reading")
	}
	record, err := h.rt.loadRecord(testProject, reading.ID)
	if err != nil || record == nil || record.PreviewDatabase {
		t.Fatalf("record %+v, err %v", record, err)
	}
}

// A container made again from its labels, as a resume does, goes by the record, which the withdrawal cleared.
func TestAContainerMadeFromOldLabelsDoesNotRejoinAWithdrawnDatabase(t *testing.T) {
	h := newHarness(t, nil)
	preview := previewOf(t, "p1")
	preview.PreviewDatabase = true
	h.rollout(preview, "dep-1")
	if err := h.rt.WithdrawPreviewDatabase(context.Background(), testDB, preview.ID, ""); err != nil {
		t.Fatal(err)
	}
	spec := containerSpec{Project: testProject, AppID: preview.ID, Preview: true, PreviewDatabase: true}
	if err := h.rt.joinPreviewDatabase(context.Background(), spec, "later-container"); err != nil {
		t.Fatal(err)
	}
	if database := h.engine.networks[previewDatabaseNet]; database != nil {
		t.Fatalf("the database network is back: %+v", database)
	}
}
