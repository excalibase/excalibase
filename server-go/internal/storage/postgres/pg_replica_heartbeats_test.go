//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"
)

func TestReplicaHeartbeats_AReplicaBeatsAndAgesAndIsForgottenAfterADay(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	beats := NewReplicaHeartbeats(store.ProbeDB())

	if err := beats.Beat(ctx, "pod-a"); err != nil {
		t.Fatal(err)
	}
	ages, err := beats.Ages(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if age, ok := ages["pod-a"]; !ok || age < 0 || age > time.Minute {
		t.Fatalf("ages = %v, want pod-a seconds old", ages)
	}

	if _, err := store.DB().ExecContext(ctx, `UPDATE replica_heartbeats SET last_seen = now() - interval '2 days' WHERE replica = 'pod-a'`); err != nil {
		t.Fatal(err)
	}
	if err := beats.Beat(ctx, "pod-b"); err != nil {
		t.Fatal(err)
	}
	ages, _ = beats.Ages(ctx)
	if _, kept := ages["pod-a"]; kept {
		t.Fatalf("a replica gone for two days is still listed: %v", ages)
	}
	if _, ok := ages["pod-b"]; !ok {
		t.Fatalf("the beating replica is missing: %v", ages)
	}
}

func TestReplicaHeartbeats_ABeatNeverTakesAConnectionFromTheRequestPool(t *testing.T) {
	store := testStore(t)
	before := store.DB().Stats().InUse
	if err := NewReplicaHeartbeats(store.ProbeDB()).Beat(context.Background(), "pod-a"); err != nil {
		t.Fatal(err)
	}
	if after := store.DB().Stats().InUse; after != before {
		t.Fatalf("request pool in use went from %d to %d", before, after)
	}
}

func TestReplicaHeartbeats_ADatabaseThatIsGoneIsAnErrorNotASilentBeat(t *testing.T) {
	store := testStore(t)
	probe := store.ProbeDB()
	beats := NewReplicaHeartbeats(probe)
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	if err := beats.Beat(context.Background(), "pod-a"); err == nil {
		t.Error("a beat on a closed connection reported success")
	}
	if _, err := beats.Ages(context.Background()); err == nil {
		t.Error("reading ages from a closed connection reported success")
	}
}
