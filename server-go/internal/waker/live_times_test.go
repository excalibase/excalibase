//go:build live

package waker_test

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestLiveWakeTimes measures a wake three ways, warm (the pod kept, shrunk) and cold (the pod removed): the database
// alone (the wake service, as the engine's POST /wake and the waker call it), the first psql query through the public
// port (the waker), and the first engine call that returns rows. Needs WAKER_ENGINE_IMAGE; WAKER_AFTERWAKE_DELAY
// stands in for the watcher restart.
func TestLiveWakeTimes(t *testing.T) {
	image := os.Getenv("WAKER_ENGINE_IMAGE")
	if image == "" {
		t.Skip("WAKER_ENGINE_IMAGE is not set")
	}
	rig := &liveRig{admin: liveClient(t, "WAKER_ADMIN_KUBECONFIG"), pool: liveClient(t, "WAKER_POOL_KUBECONFIG"), routes: newMemRoutes(), plaintext: true, queryStats: true}
	routes := &engineRoutes{r: rig}
	rig.extra = routes.mount
	ctx := context.Background()
	rig.createDatabase(t, ctx)
	rig.buildControlPlane(t, ctx)
	rig.startWakerPod(t, ctx)
	rig.startClientPod(t, ctx)
	for _, database := range []string{"postgres", "app"} {
		if _, err := rig.admin.ExecInPod(ctx, liveNS, livePod, "postgres", []string{"psql", "-U", "postgres", "-d", database, "-c", "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"}); err != nil {
			t.Fatal(err)
		}
	}
	rig.psqlAdmin(t, ctx, "CREATE TABLE t(id int); INSERT INTO t SELECT generate_series(1, 1000); CREATE TABLE items(id int); INSERT INTO items SELECT generate_series(1, 1000)")
	if _, err := rig.admin.ExecInPod(ctx, liveNS, livePod, "postgres", []string{"psql", "-U", "postgres", "-d", "app", "-c", "GRANT ALL ON items TO app"}); err != nil {
		t.Fatal(err)
	}
	rig.startEngine(t, ctx, image)
	if first := rig.engineCall(t, ctx, graphqlCall); !first.served() {
		t.Fatalf("the awake engine answered %d: %s", first.status, first.body)
	}

	states := []string{"warm", "cold"}
	if only := os.Getenv("WAKER_STATES"); only != "" {
		states = []string{only}
	}
	for _, state := range states {
		for _, kind := range []string{"database only", "first psql", "first engine call"} {
			rig.sleepWhenIdle(t, ctx)
			if state == "cold" {
				if err := rig.poolSteps.Cool(ctx, rig.db); err != nil {
					t.Fatalf("cool: %v", err)
				}
			}
			started := time.Now()
			switch kind {
			case "database only":
				if _, err := rig.wake.WakeProject(ctx, liveProject); err != nil {
					t.Fatalf("wake: %v", err)
				}
			case "first psql":
				rig.clientQuery(t, ctx, "select count(*) from t")
			default:
				rig.callUntilServed(t, ctx, graphqlCall)
			}
			t.Logf("TIME %s wake, %s: %d ms", state, kind, time.Since(started).Milliseconds())
			rig.afterEngineWake(t, ctx)
		}
	}
}
