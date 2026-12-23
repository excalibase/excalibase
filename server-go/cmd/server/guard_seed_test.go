//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// guardTenant is one customer and everything they own, made through the routes a customer uses.
type guardTenant struct {
	owner *pgPerson
	org   string
	// pat is an access key of the owner, which MCP clients send.
	pat string
	// postgres, mysql and failed are three database projects in the states customers meet.
	postgres, mysql, failed pgProject
	// ids holds the id of each seeded resource, by the path parameter that names it.
	ids map[string]string
}

// seedTenant makes the customer. A seed step the server refuses is reported, so the walk cannot
// quietly lose the resource it was meant to read.
func (w *guardWorld) seedTenant(name string) *guardTenant {
	w.t.Helper()
	owner := w.signUp(name)
	tenant := &guardTenant{owner: owner, org: w.orgOf(owner), ids: map[string]string{}}
	// Three projects and more need a paid plan.
	if _, err := w.store.DB().Exec(`UPDATE orgs SET tier = 'ENTERPRISE' WHERE id = $1`, tenant.org); err != nil {
		w.t.Fatalf("raise the plan: %v", err)
	}
	// A verified account, so the trust limit does not stand between the walk and containers.
	if _, err := w.store.DB().Exec(`INSERT INTO user_trust (user_id, state, method, reason) VALUES ($1, 'full', 'admin', 'guard')
		ON CONFLICT (user_id) DO UPDATE SET state = 'full', method = 'admin'`, owner.id); err != nil {
		w.t.Fatalf("verify the account: %v", err)
	}
	tenant.pat = w.token(owner, map[string]any{"scopes": []string{"read", "write"}})
	tenant.postgres = w.project(owner, tenant.org, name+"shop")
	tenant.mysql = w.database(tenant, name+"mysql", domain.MySQL, "ACTIVE")
	tenant.failed = w.database(tenant, name+"broken", domain.PostgreSQL, "FAILED")
	tenant.ids["projectId"], tenant.ids["orgId"], tenant.ids["userId"] = tenant.postgres.key, tenant.org, owner.id
	w.seedResources(tenant)
	return tenant
}

// database is a project holding one database of the engine in the state.
func (w *guardWorld) database(tenant *guardTenant, name string, engine domain.DatabaseType, status string) pgProject {
	w.t.Helper()
	created := w.setup(tenant.owner.session, http.MethodPost, "/api/projects", jsonOf(map[string]string{"orgId": tenant.org, "name": name}), http.StatusCreated)
	project := pgProject{container: asString(created["id"]), key: "proj-" + name}
	port := 5432
	inst := &domain.DatabaseInstance{ProjectID: project.key, ProjectName: name, OrgID: tenant.org, OwnerID: tenant.owner.id, DBType: engine,
		Tier: domain.Enterprise, Namespace: tenant.org + "-" + project.key, DeploymentMode: domain.ModeK8s, Host: project.key + "-rw.svc",
		Port: &port, DatabaseName: "appdb", Username: "app", Password: testutil.FixturePassword(name), Status: status}
	err := w.store.WithV2Writer(context.Background(), func(writer storage.ProjectWriter) error {
		_, err := writer.InsertContainerDatabase(context.Background(), inst, project.container, false)
		return err
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return project
}

// guardSeed is one resource: the path parameter it answers to, the route that makes it, and the
// field of the answer that holds its id ("" keeps the value given in the body as `id`).
type guardSeed struct {
	param, path, body, field, id string
}

func (w *guardWorld) seedResources(tenant *guardTenant) {
	w.t.Helper()
	base := "/api/projects/" + tenant.postgres.key
	org := "/api/orgs/" + tenant.org
	seeds := []guardSeed{
		{"appId", base + "/apps/", `{"name":"web","image":"nginx:1.27","port":8080,"replicas":1}`, "id", ""},
		{"key", base + "/functions/secrets", `{"key":"API_KEY","value":"customer-value"}`, "key", ""},
		{"fnId", base + "/functions/", `{"id":"hello","name":"hello","files":[{"path":"index.ts","content":"export default async () => new Response('ok')"}]}`, "", "hello"},
		{"bucket", base + "/storage/buckets", `{"name":"photos"}`, "name", ""},
		{"siteId", base + "/sites/", `{"name":"web"}`, "id", ""},
		{"drainId", base + "/log-drains/", `{"name":"drain","kind":"http","url":"https://logs.example.test/in"}`, "id", ""},
		{"keyId", base + "/sdk-keys/", `{"name":"web","keyType":"publishable"}`, "keyId", ""},
		{"policyId", org + "/iam/policies/", `{"name":"readers","document":{"version":1,"statements":[{"effect":"allow","actions":["project:create"],"resources":["*"]}]}}`, "id", ""},
		{"accountId", org + "/iam/service-accounts/", `{"name":"ci"}`, "id", ""},
		{"inviteId", org + "/members/", `{"email":"invitee@guard.example.test","role":"developer"}`, "", "x"},
		{"tokenHash", "/api/auth/tokens", `{"name":"second","scopes":["read"],"expiresIn":"30d"}`, "accessKeyId", ""},
	}
	for _, seed := range seeds {
		code, body := w.call(tenant.owner.session, http.MethodPost, seed.path, seed.body)
		if code >= 300 {
			w.t.Logf("seed %s: %d %s", seed.param, code, strings.TrimSpace(body))
			continue
		}
		answer := map[string]any{}
		_ = json.Unmarshal([]byte(body), &answer)
		if id := asString(answer[seed.field]); id != "" {
			seed.id = id
		}
		tenant.ids[seed.param] = seed.id
		w.t.Logf("seeded %s=%s", seed.param, seed.id)
	}
	app := base + "/apps/" + tenant.ids["appId"]
	// A secret variable: what the app answers about it must not say where it is kept.
	if code, answer := w.call(tenant.owner.session, http.MethodPut, app+"/secrets/DB_PASSWORD", `{"value":"customer-value"}`); code >= 300 {
		w.t.Fatalf("seed the app secret: %d %s", code, answer)
	}
	for path, body := range map[string]string{app + "/deploy": "", app + "/domains/": `{"hostname":"www.customer.example"}`} {
		code, answer := w.call(tenant.owner.session, http.MethodPost, path, body)
		w.t.Logf("seed %s: %d %s", path, code, strings.TrimSpace(answer))
	}
}
