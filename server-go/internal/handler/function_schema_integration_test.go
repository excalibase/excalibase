//go:build integration

package handler

import (
	"context"
	"database/sql"
	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/scheduler"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"net/http"
	"testing"

	_ "github.com/lib/pq"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

// schemaLibBundle is a minimal `@excalibase/server` shim that the integration
// test ships alongside the user's schema.ts. It mirrors the real lib's
// behaviour just enough for an old bundle to run.
const schemaLibBundle = `
const validator = (kind) => ({ kind, parse: (v) => v, toJsonSchema: () => ({ type: kind }) });
export const v = {
  string: () => validator("string"),
  number: () => validator("number"),
  id: (table) => ({
    kind: "id",
    tableName: table,
    parse: (v) => v,
    toJsonSchema: () => ({ type: "string", "x-convex-id": table }),
  }),
  object: (shape) => ({
    kind: "object",
    shape,
    parse: (v) => v,
    toJsonSchema: () => {
      const properties = {};
      const required = [];
      for (const k of Object.keys(shape)) {
        properties[k] = shape[k].toJsonSchema();
        required.push(k);
      }
      return { type: "object", properties, required, additionalProperties: false };
    },
  }),
};
export function defineTable(validator) {
  const indexes = [];
  function rebuild() {
    return {
      validator,
      indexes,
      searchIndexes: [],
      vectorIndexes: [],
      index(name, fields) { indexes.push({ name, fields }); return rebuild(); },
      searchIndex() { return rebuild(); },
      vectorIndex() { return rebuild(); },
    };
  }
  return rebuild();
}
export function defineSchema(tables) {
  const out = { tables: {} };
  for (const [name, b] of Object.entries(tables)) {
    const base = b.validator.toJsonSchema();
    const properties = { ...base.properties };
    properties._id = { type: "string", "x-convex-id": name };
    properties._creationTime = { type: "number" };
    out.tables[name] = {
      validator: { type: "object", properties, required: base.required, additionalProperties: false },
      indexes: b.indexes,
      searchIndexes: b.searchIndexes,
      vectorIndexes: b.vectorIndexes,
    };
  }
  globalThis.__excalibase_schema = out;
  return { tables, toJsonSchema: () => out };
}
`

func setupSchemaPG(t *testing.T) (*sql.DB, func()) {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	c, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("fn_schema_test"),
			postgres.WithUsername("postgres"),
			postgres.WithPassword("postgres"),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	connStr, _ := c.ConnectionString(ctx, "sslmode=disable")
	db, err := sql.Open("postgres", connStr)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	return db, func() {
		db.Close()
		_ = c.Terminate(ctx)
	}
}

// oldSchemaBundle declares an index on a table the customer has and one table they do not have.
const oldSchemaBundle = `
import { defineSchema, defineTable, v } from "./_lib.ts";
defineSchema({
  notes: defineTable(v.object({ title: v.string() })).index("by_title", ["title"]),
  extra: defineTable(v.object({ x: v.string() })),
});
export default () => new Response("ok");
`

// nosqlAsItIs is all the customer has in nosql: columns, indexes and rows.
func nosqlAsItIs(t *testing.T, db *sql.DB) string {
	t.Helper()
	var found string
	if err := db.QueryRow(`SELECT
		(SELECT string_agg(table_name || '.' || column_name, ',' ORDER BY table_name, column_name) FROM information_schema.columns WHERE table_schema = 'nosql')
		|| ' | ' || (SELECT string_agg(indexname, ',' ORDER BY indexname) FROM pg_indexes WHERE schemaname = 'nosql')
		|| ' | ' || (SELECT string_agg(_id || doc::text, ',' ORDER BY _id) FROM nosql.notes)`).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

// EXC-1556: functions have no way to the NoSQL store any more, so a deploy that still declares its tables deploys
// and leaves the customer's nosql schema as it is.
func TestDeploy_AnOldBundleLeavesTheCustomersNosqlAlone(t *testing.T) {
	db, cleanup := setupSchemaPG(t)
	defer cleanup()
	for _, statement := range []string{
		`CREATE SCHEMA nosql`,
		`CREATE TABLE nosql.notes (_id text PRIMARY KEY, doc jsonb)`,
		`INSERT INTO nosql.notes VALUES ('1', '{"title":"mine"}'), ('2', '{}')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	before := nosqlAsItIs(t, db)
	f := setupRestartHandler(t)
	f.runtime.start(t)
	f.handler.SetSchedulerDBFn(func(context.Context, string) (*sql.DB, error) { return db, nil })
	if err := scheduler.EnsureTables(t.Context(), db); err != nil {
		t.Fatal(err)
	}

	body := map[string]any{"id": "old", "name": "old", "files": []map[string]string{
		{"path": "_lib.ts", "content": schemaLibBundle}, {"path": testIndexTS, "content": oldSchemaBundle}}}
	for range 2 { // deployed again, as its owner does
		if w := doJSON(f.router, http.MethodPost, testRestartBase+"/", body); w.Code != http.StatusCreated {
			t.Fatalf("the old bundle does not deploy: %d %s", w.Code, w.Body.String())
		}
	}
	if w := doJSON(f.router, http.MethodPost, testRestartBase+"/old/invoke", map[string]any{}); w.Code != http.StatusOK {
		t.Fatalf("call: %d %s", w.Code, w.Body.String())
	}
	if after := nosqlAsItIs(t, db); after != before {
		t.Fatalf("the deploy changed the customer's nosql schema:\nbefore %s\nafter  %s", before, after)
	}
}
