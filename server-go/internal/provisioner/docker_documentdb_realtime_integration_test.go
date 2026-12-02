//go:build integration

package provisioner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Realtime on a DocumentDB project on the real engine (EXC-929).
//
// Run: go test -tags=integration ./internal/provisioner/ -run TestDockerDocumentDBRealtime -v

type documentDBProject struct {
	docker    *RealDockerClient
	p         *DockerPostgreSQLProvisioner
	projectID string
	result    *ProvisioningResult
}

func realtimeDocumentDB(ctx context.Context, t *testing.T, prefix string, realtime bool) documentDBProject {
	t.Helper()
	docker := requireDocker(t)
	t.Cleanup(func() { docker.Close() })
	projectID := fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano()%1_000_000)
	p := NewDockerPostgreSQLProvisioner(docker)
	p.SetDocumentDBRealtime(realtime)
	req := domain.ProvisioningRequest{ProjectName: projectID, DBType: domain.PostgreSQL, PostgresVersion: "17", DocumentDB: true}
	result, err := p.Provision(ctx, req, config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1, StorageSize: "10Gi"}, func(domain.ProvisioningStage) {})
	t.Cleanup(func() { _ = p.Deprovision(context.Background(), DatabaseContainerName(projectID), projectID) })
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	project := documentDBProject{docker: docker, p: p, projectID: projectID, result: result}
	project.sql(ctx, t, "GRANT "+config.DocumentDBExtension+"_admin_role TO \""+result.Username+"\"")
	return project
}

// sql runs statements as the superuser in the DocumentDB database and returns
// the unaligned answer.
func (d documentDBProject) sql(ctx context.Context, t *testing.T, statements string) string {
	t.Helper()
	cmd := []string{"psql", "-X", "-q", "-At", "-U", defaultPostgresSuperuser, "-d", config.DocumentDBDatabase, "-v", "ON_ERROR_STOP=1", "-f", "-"}
	out, err := d.docker.ExecInContainerStdin(ctx, d.result.Namespace, cmd, statements+";\n")
	if err != nil {
		t.Fatalf("%s: %v", statements, err)
	}
	return strings.TrimSpace(out)
}

// asWatcher runs one statement as cdc_watcher and returns its error.
func (d documentDBProject) asWatcher(ctx context.Context, statement string) error {
	cmd := []string{"psql", "-X", "-q", "-At", "-U", "cdc_watcher", "-d", config.DocumentDBDatabase, "-v", "ON_ERROR_STOP=1", "-f", "-"}
	_, err := d.docker.ExecInContainerStdin(ctx, d.result.Namespace, cmd, statement+";\n")
	return err
}

func (d documentDBProject) replicaIdentity(ctx context.Context, t *testing.T, collection string) string {
	t.Helper()
	return d.sql(ctx, t, `SELECT c.relreplident FROM documentdb_api_catalog.collections k
JOIN pg_class c ON c.relname = 'documents_' || k.collection_id
JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'documentdb_data'
WHERE k.database_name = 'shop' AND k.collection_name = '`+collection+`'`)
}

func TestDockerDocumentDBRealtimeNewProjectLogsWholeDocuments(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	project := realtimeDocumentDB(ctx, t, "it-ddbrt", true)
	if level := project.sql(ctx, t, "SHOW wal_level"); level != "logical" {
		t.Fatalf("wal_level %q", level)
	}

	client := mongoFromHost(ctx, t, project.docker, project.projectID, project.result.Namespace, project.result.Username, project.result.Password)
	defer func() { _ = client.Disconnect(ctx) }()
	shop := client.Database("shop")
	if _, err := shop.Collection("orders").InsertOne(ctx, bson.M{"_id": "a1", "owner": "alice"}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	if got := project.replicaIdentity(ctx, t, "orders"); got != "f" {
		t.Fatalf("an implicitly created collection logs replica identity %q, want f", got)
	}
	collMod := bson.D{{Key: "collMod", Value: "orders"}, {Key: "changeStreamPreAndPostImages", Value: bson.M{"enabled": false}}}
	if err := shop.RunCommand(ctx, collMod).Err(); err != nil {
		t.Logf("collMod changeStreamPreAndPostImages: %v", err)
	}
	if got := project.replicaIdentity(ctx, t, "orders"); got != "f" {
		t.Fatalf("collMod left replica identity %q", got)
	}
	project.sql(ctx, t, `SELECT documentdb_api.shard_collection('shop', 'orders', '{"owner": "hashed"}', false)`)
	if got := project.replicaIdentity(ctx, t, "orders"); got != "f" {
		t.Fatalf("a reshard left replica identity %q", got)
	}

	published := project.sql(ctx, t, `SELECT string_agg(coalesce(schemaname || '.' || tablename, ''), ',' ORDER BY schemaname, tablename)
FROM pg_publication_tables WHERE pubname = '`+config.DocumentDBWatcherPublication+`' AND schemaname <> 'documentdb_data'`)
	if published != "documentdb_api_catalog.collections" {
		t.Fatalf("the publication holds %q beside the document schema", published)
	}
	// The whole schema is published; its tables that hold no collection (retryable_writes) the watcher withholds.
	if got := project.sql(ctx, t, `SELECT count(*) FROM pg_publication_tables WHERE pubname = '`+config.DocumentDBWatcherPublication+`'
AND schemaname = 'documentdb_data' AND tablename LIKE 'documents_%'`); got == "0" {
		t.Fatal("no collection table is published")
	}
	if set := project.sql(ctx, t, config.DocumentDBRealtimePublicationCheckSQL); set != "t" {
		t.Fatalf("the project does not read as set up: %q", set)
	}
}

// Registration creates cdc_watcher after the bootstrap; the realtime SQL run
// again gives it exactly the plan's grants.
func TestDockerDocumentDBRealtimeWatcherHasExactlyItsGrants(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	project := realtimeDocumentDB(ctx, t, "it-ddbgr", true)
	project.sql(ctx, t, `SELECT documentdb_api.create_collection('shop', 'orders')`)
	project.sql(ctx, t, "CREATE ROLE cdc_watcher LOGIN REPLICATION")
	project.sql(ctx, t, strings.Join(config.DocumentDBRealtimeSQL(), ";\n"))

	allowed := []string{
		"SELECT count(*) FROM documentdb_api_catalog.collections",
		"SELECT count(*) FROM pg_replication_slots",
		"SELECT to_regclass('pg_dist_partition') IS NULL",
		"INSERT INTO " + config.DocumentDBSlotOwnersTable + " (slot_name, owner_id) VALUES ('cdc_documentdb', 'pod-1')",
		"UPDATE " + config.DocumentDBSlotOwnersTable + " SET heartbeat_at = now()",
	}
	for _, statement := range allowed {
		if err := project.asWatcher(ctx, statement); err != nil {
			t.Errorf("refused %s: %v", statement, err)
		}
	}
	// USAGE on exactly these schemas: the planner hook's two, the catalog and the registry.
	usable := project.sql(ctx, t, `SELECT string_agg(nspname, ',' ORDER BY nspname) FROM pg_namespace
WHERE has_schema_privilege('cdc_watcher', oid, 'USAGE') AND nspname NOT IN ('pg_catalog', 'information_schema', 'public')`)
	if want := "documentdb_api_catalog,documentdb_api_internal,documentdb_core,excalibase_cdc"; usable != want {
		t.Errorf("cdc_watcher may use schemas %q, want %q", usable, want)
	}
	collection := project.sql(ctx, t, "SELECT collection_id FROM documentdb_api_catalog.collections WHERE collection_name = 'orders'")
	refused := []string{
		"SELECT count(*) FROM documentdb_data.documents_" + collection,
		"CREATE TABLE excalibase_cdc.anything (id int)",
		"DELETE FROM " + config.DocumentDBSlotOwnersTable,
		"ALTER TABLE documentdb_data.documents_" + collection + " REPLICA IDENTITY DEFAULT",
		"CREATE PUBLICATION mine FOR TABLES IN SCHEMA documentdb_data",
		`SELECT documentdb_api.find_cursor_first_page('shop', '{"find": "orders"}')`,
	}
	for _, statement := range refused {
		if err := project.asWatcher(ctx, statement); err == nil {
			t.Errorf("allowed %s", statement)
		}
	}
}

// An existing project decodes logically only after one restart, which the
// caller must allow; Mongo clients reach it again after.
func TestDockerDocumentDBRealtimeExistingProjectRestartsOnlyWhenAllowed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	project := realtimeDocumentDB(ctx, t, "it-ddbex", false)
	project.sql(ctx, t, `SELECT documentdb_api.create_collection('shop', 'orders')`)
	if got := project.replicaIdentity(ctx, t, "orders"); got == "f" {
		t.Fatal("realtime off, yet the collection logs whole documents")
	}

	walCap := slotWALCap(config.TierConfig{StorageSize: "10Gi"})
	_, err := project.p.EnableDocumentDBRealtime(ctx, project.projectID, project.result.Namespace, walCap, false)
	if !errors.Is(err, ErrDocumentDBRealtimeNeedsRestart) {
		t.Fatalf("err %v, want the restart named", err)
	}
	if level := project.sql(ctx, t, "SHOW wal_level"); level == "logical" {
		t.Fatal("a refused step changed the server")
	}
	restarted, err := project.p.EnableDocumentDBRealtime(ctx, project.projectID, project.result.Namespace, walCap, true)
	if err != nil || !restarted {
		t.Fatalf("restarted %v err %v", restarted, err)
	}
	if level := project.sql(ctx, t, "SHOW wal_level"); level != "logical" {
		t.Fatalf("wal_level %q after the restart", level)
	}
	client := mongoFromHost(ctx, t, project.docker, project.projectID, project.result.Namespace, project.result.Username, project.result.Password)
	defer func() { _ = client.Disconnect(ctx) }()
	if _, err := client.Database("shop").Collection("orders").InsertOne(ctx, bson.M{"_id": "b1"}); err != nil {
		t.Fatalf("the gateway does not serve after the restart: %v", err)
	}
	again, err := project.p.EnableDocumentDBRealtime(ctx, project.projectID, project.result.Namespace, walCap, false)
	if err != nil || again {
		t.Fatalf("a second run restarted=%v err=%v, want nothing to do", again, err)
	}
}
