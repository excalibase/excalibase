//go:build integration

package handler

import (
	"context"
	"database/sql"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1077: an owner may drop the public schema. The next schema change made
// through the platform puts it back.

type appAndOwnerPools struct {
	projectPools
	app, owner *sql.DB
}

func (p appAndOwnerPools) Open(context.Context, string) (*sql.DB, error)      { return p.app, nil }
func (p appAndOwnerPools) OpenOwner(context.Context, string) (*sql.DB, error) { return p.owner, nil }

type publicSchemaProject struct {
	owner, app *sql.DB
	router     chi.Router
}

func startPublicSchemaProject(t *testing.T, image string, restore bool) *publicSchemaProject {
	t.Helper()
	super, logins := startProjectPGImage(t, image)
	mustExecE2E(t, super, `CREATE ROLE `+runtimeTestOwner+` LOGIN PASSWORD '`+runtimeTestOwnerPassword+`'`)
	mustExecE2E(t, super, `ALTER DATABASE tenant OWNER TO `+runtimeTestOwner)
	mustExecE2E(t, super, `GRANT CREATE ON DATABASE tenant TO excalibase_app; GRANT ALL ON SCHEMA public TO excalibase_app`)
	mustExecE2E(t, super, pgroles.CustomerRoleSQL(runtimeTestOwner)+pgroles.OwnerAccessSQL(runtimeTestOwner))
	p := &publicSchemaProject{
		owner: openWiringDB(t, map[string]string{"host": logins["auth_admin"]["host"], "port": logins["auth_admin"]["port"],
			"database": "tenant", "username": runtimeTestOwner, "password": runtimeTestOwnerPassword}),
		app: openWiringDB(t, logins["excalibase_app"]),
	}
	h := NewSchemaHandler(appAndOwnerPools{app: p.app, owner: p.owner}, 10*time.Second)
	p.router = chi.NewRouter()
	p.router.Route("/{projectId}", func(r chi.Router) {
		if restore {
			r.Use(h.RestorePublicSchema)
		}
		h.RoutesInner(r)
	})
	return p
}

func (p *publicSchemaProject) createTableThroughThePlatform(t *testing.T) {
	t.Helper()
	w := schemaRequest(p.router, http.MethodPost, "/proj-1/ddl", `{"sql":"CREATE TABLE from_studio (id int)"}`)
	if w.Code != http.StatusOK {
		t.Logf("ddl answered %d %s", w.Code, w.Body.String())
	}
}

func (p *publicSchemaProject) ownerReadsIt() error {
	_, err := p.owner.Exec(`SELECT * FROM public.from_studio`)
	return err
}

func TestSchemaChange_PutsBackADroppedPublicSchema(t *testing.T) {
	t.Parallel()
	for name, image := range map[string]string{"16": testimages.Postgres16Alpine, "15": testimages.Postgres15Alpine} {
		t.Run(name, func(t *testing.T) {
			p := startPublicSchemaProject(t, image, true)
			mustExecE2E(t, p.owner, `DROP SCHEMA public CASCADE`)

			p.createTableThroughThePlatform(t)

			if err := p.ownerReadsIt(); err != nil {
				t.Fatalf("the owner cannot read the table: %v", err)
			}
			var everyone bool
			if err := p.app.QueryRow(`SELECT has_schema_privilege('public', 'public', 'USAGE')`).Scan(&everyone); err != nil || !everyone {
				t.Fatalf("public lost its USAGE for every role (%v)", err)
			}
			mustExecE2E(t, p.owner, `DROP SCHEMA public CASCADE`)
		})
	}
}

func TestSchemaChange_SharesAPublicSchemaTheOwnerReCreated(t *testing.T) {
	p := startPublicSchemaProject(t, testimages.Postgres16Alpine, true)
	mustExecE2E(t, p.owner, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`)

	p.createTableThroughThePlatform(t)

	if err := p.ownerReadsIt(); err != nil {
		t.Fatalf("the owner cannot read the table the platform created: %v", err)
	}
}

// The control: without the step, the same request leaves no table behind.
func TestSchemaChange_WithoutTheStepADroppedPublicSchemaStaysDropped(t *testing.T) {
	p := startPublicSchemaProject(t, testimages.Postgres16Alpine, false)
	mustExecE2E(t, p.owner, `DROP SCHEMA public CASCADE`)

	p.createTableThroughThePlatform(t)

	if err := p.ownerReadsIt(); err == nil {
		t.Fatal("the table exists without the step, so the tests above prove nothing")
	}
}
