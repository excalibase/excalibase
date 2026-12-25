//go:build integration

package service

import (
	"context"
	"database/sql"
	"net/url"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-956: the script a promoted replica runs to close what its base backup carried, against a real database.

func loginOf(t *testing.T, c *platformSchemaCase, role string) bool {
	t.Helper()
	return scanBool(t, c.admin, `SELECT rolcanlogin FROM pg_roles WHERE rolname = $1`, role)
}

func replicationOf(t *testing.T, c *platformSchemaCase, role string) bool {
	t.Helper()
	return scanBool(t, c.admin, `SELECT rolreplication FROM pg_roles WHERE rolname = $1`, role)
}

// Only a login the source's replicas used is closed: a customer role that merely looks like one is not. Neither
// "replicator" (the underscore would be a wildcard) nor a "replica_" role that cannot replicate is touched.
func TestCloseCarriedLogins_ClosesOnlyAReplicationRoleOfThePrefix(t *testing.T) {
	t.Parallel()
	c := newPlatformSchemaCase(t)
	mustExec(t, c.admin, `CREATE ROLE replica_streamer LOGIN REPLICATION PASSWORD 'carried-from-the-source'`)
	mustExec(t, c.admin, `CREATE ROLE replicator LOGIN REPLICATION PASSWORD 'customer-owned'`)
	mustExec(t, c.admin, `CREATE ROLE replica_reader LOGIN PASSWORD 'customer-owned-too'`)
	mustExec(t, c.admin, closeCarriedRolesSQL)
	if loginOf(t, c, "replica_streamer") || replicationOf(t, c, "replica_streamer") {
		t.Error("the replication login the base backup carried still works")
	}
	if scanBool(t, c.admin, `SELECT rolpassword IS NOT NULL FROM pg_authid WHERE rolname = 'replica_streamer'`) {
		t.Error("the carried login keeps its password")
	}
	if !loginOf(t, c, "replicator") || !replicationOf(t, c, "replicator") {
		t.Error("a customer role named replicator was closed: the underscore matched any character")
	}
	if !loginOf(t, c, "replica_reader") {
		t.Error("a customer role named replica_reader, with no REPLICATION, was closed")
	}
}

// realExecClient answers the exec calls of a promotion on a real database: the same argv and stdin the cluster's
// pod would get, run in the container.
type realExecClient struct {
	*k8s.MockClient
	pg *rolePostgres
}

func (c realExecClient) ExecInPod(_ context.Context, _, _, _ string, cmd []string) (string, error) {
	return c.pg.execOutputStdin(cmd, "")
}

func (c realExecClient) ExecInPodStdin(_ context.Context, _, _, _ string, cmd []string, stdin string) (string, error) {
	return c.pg.execOutputStdin(cmd, stdin)
}

// weirdDatabase is a customer database whose name no unquoted statement, argument or line could carry.
const weirdDatabase = `shop "db" -x`

// connectToDatabase opens the superuser's connection to a database by any name.
func (c *platformSchemaCase) connectToDatabase(t *testing.T, database string) *sql.DB {
	t.Helper()
	dsn := "postgres://postgres:p@" + c.pg.host + ":" + c.pg.port + "/" + url.PathEscape(database) + "?sslmode=disable"
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func (c *platformSchemaCase) subscribeIn(t *testing.T, database, name string) {
	t.Helper()
	db := c.admin
	if database != "app" {
		db = c.connectToDatabase(t, database)
	}
	mustExec(t, db, `CREATE SUBSCRIPTION `+name+` CONNECTION 'host=127.0.0.1 port=1 dbname=none' PUBLICATION nothing WITH (connect = false, slot_name = '`+name+`_slot')`)
	mustExec(t, db, `ALTER SUBSCRIPTION `+name+` ENABLE`)
	if !scanBool(t, db, `SELECT subenabled FROM pg_subscription WHERE subname = $1`, name) {
		t.Fatalf("the subscription %s could not be made to run, so the test proves nothing", name)
	}
}

func (c *platformSchemaCase) subscriptionEnabled(t *testing.T, database, name string) bool {
	t.Helper()
	db := c.admin
	if database != "app" {
		db = c.connectToDatabase(t, database)
	}
	return scanBool(t, db, `SELECT subenabled FROM pg_subscription WHERE subname = $1`, name)
}

// The promotion connects to one database, and a subscription belongs to the database it was made in. A
// subscription in a customer database must be disabled where it lives, and one in another must not stop the rest.
func TestCloseCarriedLogins_DisablesSubscriptionsInEveryDatabaseThroughThePromotionsOwnExec(t *testing.T) {
	t.Parallel()
	c := newPlatformSchemaCase(t)
	mustExec(t, c.admin, `CREATE DATABASE "shop ""db"" -x"`)
	mustExec(t, c.admin, `CREATE DATABASE "dbname=postgres"`)
	mustExec(t, c.admin, `CREATE DATABASE "a=b"`)
	mustExec(t, c.admin, `CREATE ROLE replica_streamer LOGIN REPLICATION PASSWORD 'carried'`)
	c.subscribeIn(t, "app", "in_app")
	c.subscribeIn(t, weirdDatabase, "in_weird")
	c.subscribeIn(t, "dbname=postgres", "in_conninfo")
	c.subscribeIn(t, "a=b", "in_equals")

	svc, _, kube := setupProvisioningTest(t)
	promoted := &domain.DatabaseInstance{ProjectID: "proj-promoted01", Namespace: "ns-promoted", Infra: domain.NewInfraNames("proj-promoted01")}
	cluster := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster",
		"metadata": map[string]interface{}{"name": promoted.Infra.PostgresCluster(), "namespace": promoted.Namespace},
		"status":   map[string]interface{}{"currentPrimary": promoted.Infra.PostgresCluster() + "-1"},
	}}
	kube.CRDs[promoted.Namespace+"/"+promoted.Infra.PostgresCluster()] = cluster
	svc.k8sClient = realExecClient{MockClient: kube, pg: c.pg}

	if err := svc.closeCarriedLogins(context.Background(), promoted); err != nil {
		t.Fatalf("closing the carried logins: %v", err)
	}
	for database, name := range map[string]string{"app": "in_app", weirdDatabase: "in_weird", "dbname=postgres": "in_conninfo", "a=b": "in_equals"} {
		if c.subscriptionEnabled(t, database, name) {
			t.Errorf("the subscription %s in %q is still enabled", name, database)
		}
	}
	if loginOf(t, c, "replica_streamer") {
		t.Error("the carried replication login still works")
	}
	if !strings.Contains(closeCarriedRolesSQL, "rolreplication") {
		t.Error("the role script lost its filter")
	}
}
