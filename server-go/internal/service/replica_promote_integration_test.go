//go:build integration

package service

import "testing"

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
	c := newPlatformSchemaCase(t)
	mustExec(t, c.admin, `CREATE ROLE replica_streamer LOGIN REPLICATION PASSWORD 'carried-from-the-source'`)
	mustExec(t, c.admin, `CREATE ROLE replicator LOGIN REPLICATION PASSWORD 'customer-owned'`)
	mustExec(t, c.admin, `CREATE ROLE replica_reader LOGIN PASSWORD 'customer-owned-too'`)
	mustExec(t, c.admin, closeCarriedLoginsSQL)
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

// A subscription the base backup carried would start applying a publisher's changes under this database's name.
func TestCloseCarriedLogins_DisablesEverySubscriptionTheBackupCarried(t *testing.T) {
	c := newPlatformSchemaCase(t)
	mustExec(t, c.admin, `CREATE SUBSCRIPTION carried CONNECTION 'host=127.0.0.1 port=1 dbname=none' PUBLICATION nothing WITH (connect = false, slot_name = 'carried_slot')`)
	mustExec(t, c.admin, `ALTER SUBSCRIPTION carried ENABLE`)
	if !scanBool(t, c.admin, `SELECT subenabled FROM pg_subscription WHERE subname = 'carried'`) {
		t.Fatal("the subscription could not be made to run, so the test proves nothing")
	}
	mustExec(t, c.admin, closeCarriedLoginsSQL)
	if scanBool(t, c.admin, `SELECT subenabled FROM pg_subscription WHERE subname = 'carried'`) {
		t.Error("the carried subscription is still enabled")
	}
	mustExec(t, c.admin, `ALTER SUBSCRIPTION carried SET (slot_name = NONE)`)
	mustExec(t, c.admin, `DROP SUBSCRIPTION carried`)
}
