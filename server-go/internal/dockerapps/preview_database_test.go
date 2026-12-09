package dockerapps

import (
	"context"
	"slices"
	"testing"
)

// EXC-660: a preview the Admin let read the project's database is on a network with the database; without one the
// database is on none of the previews' networks.

func TestAPreviewWithDatabaseAccessPutsTheDatabaseOnThePreviewNetwork(t *testing.T) {
	h := newHarness(t, nil)
	preview := previewOf(t, "p1")
	preview.PreviewDatabase = true
	h.rollout(preview, "dep-1")

	if !slices.Contains(h.engine.networks[previewNet].members, testDB) {
		t.Fatalf("the preview cannot reach the database: %v", h.engine.networks[previewNet].members)
	}
	if containers := h.engine.appContainers(preview.ID); containers[0].config.Labels[labelPreviewDatabase] != "true" {
		t.Fatalf("the container is not marked: %v", containers[0].config.Labels)
	}
}

func TestAPreviewWithoutDatabaseAccessLeavesTheDatabaseOffItsNetwork(t *testing.T) {
	h := newHarness(t, nil)
	h.rollout(previewOf(t, "p1"), "dep-1")
	if slices.Contains(h.engine.networks[previewNet].members, testDB) {
		t.Fatalf("the database is on the preview network: %v", h.engine.networks[previewNet].members)
	}
}

func TestTheDatabaseLeavesThePreviewNetworkWithItsLastPreviewThatReadsIt(t *testing.T) {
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
	if slices.Contains(h.engine.networks[previewNet].members, testDB) {
		t.Fatalf("the database stayed on the preview network after the last preview that reads it went: %v", h.engine.networks[previewNet].members)
	}
}

func TestReconcileTakesTheDatabaseOffAPreviewNetworkNoPreviewReadsThrough(t *testing.T) {
	h := newHarness(t, nil)
	ctx := context.Background()
	preview := previewOf(t, "p1")
	preview.PreviewDatabase = true
	h.rollout(preview, "dep-1")
	if err := h.rt.updateRecord(testProject, preview.ID, func(record *appRecord) error {
		record.PreviewDatabase = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := h.rt.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(h.engine.networks[previewNet].members, testDB) {
		t.Fatalf("the database stayed on the preview network: %v", h.engine.networks[previewNet].members)
	}
}
