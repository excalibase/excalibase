//go:build integration

package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-821 reopened: Postgres 14 has no schema publications, so the platform
// probe and repair must not read pg_publication_namespace. A project on 14
// failed every reconcile with "relation pg_publication_namespace does not exist".
// Every major the catalog ships runs the same probe.
var probeMajorImages = map[string]string{"14": testimages.Postgres14, "15": testimages.Postgres15, "16": testimages.Postgres16, "17": testimages.Postgres17}

func TestPlatformProbe_RunsOnEveryShippedMajor(t *testing.T) {
	t.Parallel()
	for _, major := range []string{"14", "15", "16", "17"} {
		t.Run("postgres "+major, func(t *testing.T) {
			c := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, probeMajorImages[major]))
			c.register(t)
			c.seedAuthUsers(t)

			inst := &domain.DatabaseInstance{DatabaseName: "app", Username: customerOwner}
			if _, err := probePlatform(context.Background(), c.pg.execer(), inst); err != nil {
				t.Fatalf("batched probe: %v", err)
			}
			if c.probe(t) {
				t.Error("a freshly registered project reads as drifted")
			}
			mustExec(t, c.admin, `CREATE FUNCTION auth.planted() RETURNS int LANGUAGE sql AS 'SELECT 1'`)
			mustExec(t, c.admin, `ALTER FUNCTION auth.planted() OWNER TO `+customerOwner)
			if !c.probe(t) {
				t.Error("a customer-owned function in auth is not seen as drift")
			}
		})
	}
}

// A customer publication that covers a platform table is drift on every major:
// by table everywhere, and by schema where Postgres has schema publications.
func TestPlatformProbe_SeesACustomerPublicationOfAPlatformTable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ major, publication string }{
		{"14", "FOR TABLE auth.users"},
		{"15", "FOR TABLE auth.users"},
		{"15", "FOR TABLES IN SCHEMA auth"},
		{"17", "FOR TABLES IN SCHEMA auth"},
	} {
		t.Run("postgres "+tc.major+" "+tc.publication, func(t *testing.T) {
			c := newPlatformSchemaCaseOn(t, startRolePostgresImage(t, probeMajorImages[tc.major]))
			c.register(t)
			c.seedAuthUsers(t)
			if c.probe(t) {
				t.Fatal("drifted before the publication")
			}
			mustExec(t, c.admin, `GRANT CREATE ON DATABASE app TO `+customerOwner)
			mustExec(t, c.admin, `CREATE PUBLICATION customer_pub `+tc.publication)
			mustExec(t, c.admin, `ALTER PUBLICATION customer_pub OWNER TO `+customerOwner)
			if !c.probe(t) {
				t.Errorf("a customer publication %s is not seen as drift", tc.publication)
			}
		})
	}
}
