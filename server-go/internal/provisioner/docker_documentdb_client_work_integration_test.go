//go:build integration

package provisioner

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

// EXC-1170 on a real DocumentDB with its gateway: the gateway polls as its own
// login all the time and that is not client work; a Mongo client's insert is.
// A single host does not preload pg_stat_statements for DocumentDB, so the test
// adds it, as CloudNativePG does on Kubernetes.
//
// Run: go test -tags=integration ./internal/provisioner/ -run TestDocumentDBClientWork -v
func TestDocumentDBClientWorkIsNotTheGatewaysPolling(t *testing.T) {
	docker := requireDocker(t)
	defer docker.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	projectID := fmt.Sprintf("it-docwork-%d", time.Now().UnixNano()%1_000_000)
	p := NewDockerPostgreSQLProvisioner(docker)
	limits, err := LimitsForTier(config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1})
	if err != nil {
		t.Fatal(err)
	}
	databaseLimits, gatewayLimits := DocumentDBLimits(limits)
	spec, err := DocumentDBDatabaseSpec(projectID, "17", "app", generatePassword(), "owner", databaseLimits, DocumentDBPorts{})
	if err != nil {
		t.Fatal(err)
	}
	preload := strings.Join(config.DocumentDBPreloadLibraries(), ",")
	script := strings.Replace(spec.Cmd[len(spec.Cmd)-1], preload, preload+",pg_stat_statements", 1)
	spec.Cmd[len(spec.Cmd)-1] = strings.Replace(script, "exec postgres ", "exec postgres -c pg_stat_statements.track_utility=off ", 1)
	t.Cleanup(func() { _ = p.Deprovision(context.Background(), DatabaseContainerName(projectID), projectID) })
	containerID, err := docker.CreateContainerSpec(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(p.StartHoldingPort(ctx, containerID))
	must(p.startDatabase(ctx, containerID, "app", documentDBReadyTimeout))
	must(p.bootstrapDocumentDB(ctx, containerID))
	password, err := p.createOwner(ctx, containerID, "app", "owner")
	must(err)
	_, err = docker.ExecInContainerStdin(ctx, containerID, psqlScript(config.DocumentDBDatabase),
		"CREATE EXTENSION pg_stat_statements;\nGRANT "+config.DocumentDBExtension+"_admin_role TO owner;\n")
	must(err)
	must(StartDocumentDBGateway(ctx, docker, projectID, containerID, gatewayLimits))

	read := func(documentDB bool) warmpool.ClientWork {
		t.Helper()
		out, err := docker.ExecInContainerStdin(ctx, containerID,
			[]string{"psql", "-U", "postgres", "-d", "postgres", "-XqAt", "-v", "ON_ERROR_STOP=1", "-f", "-"},
			warmpool.ClientWorkScript(documentDB))
		must(err)
		work, err := warmpool.ParseClientWork(out)
		must(err)
		return work
	}
	const quiet = 90 * time.Second
	time.Sleep(20 * time.Second)
	idle, unguarded := read(true), read(false)
	time.Sleep(quiet)
	if now := read(true); now != idle {
		t.Fatalf("an unused DocumentDB read as in use: %+v -> %+v", idle, now)
	}
	if now := read(false); now.Calls <= unguarded.Calls {
		t.Fatalf("the control is not proving anything: the gateway's polling did not count (%+v -> %+v)", unguarded, now)
	}

	client := mongoFromHost(ctx, t, docker, projectID, containerID, "owner", password)
	_, err = client.Database("shop").Collection("items").InsertOne(ctx, bson.M{"sku": "a1"})
	must(err)
	worked := read(true)
	if worked.Calls <= idle.Calls {
		t.Fatalf("a Mongo client's insert did not count: %+v -> %+v", idle, worked)
	}
	// A client that stays connected and does nothing.
	time.Sleep(quiet)
	if now := read(true); now != worked {
		t.Fatalf("an idle Mongo connection read as work: %+v -> %+v", worked, now)
	}
	_ = client.Disconnect(ctx)
}
