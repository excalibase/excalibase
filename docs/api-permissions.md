# API permissions (control plane)

The control plane stores a project's API permissions and serves them to the engine as one
document. Semantics (roles, session variables, how each surface applies a permission) are in the
engine's `docs/features/permissions.md`; this page covers the control-plane API.

## Engine read

`GET /api/provision/{projectId}/permissions/` — Developer, or a service token with `policies:read`.

- `404` for an unknown project. Every array is present, never `null`. There is no `enforced` flag.
- `version` goes up on every permission, tracked-function or function-permission write.

```json
{
  "projectId": "proj-abc",
  "version": 42,
  "tables": [
    { "table": "public.orders", "role": "user",
      "select": { "filter": {"owner_id": {"_eq": "X-Excalibase-User-Id"}}, "columns": "*", "allowAggregations": false } }
  ],
  "functions": [
    { "function": "public.search_orders", "exposedAs": "QUERY", "inferPermissions": true, "sessionArgument": null }
  ],
  "functionPermissions": [ { "function": "public.search_orders", "role": "editor" } ]
}
```

## Writes (Developer)

| Method | Path | Answer |
|---|---|---|
| PUT | `permissions/tables/{schema.table}/roles/{role}/{operation}` | 200, the stored (normalized) object |
| DELETE | `permissions/tables/{schema.table}/roles/{role}/{operation}` | 204, 404 if absent |
| POST | `tracked-functions/` `{"function","inferPermissions","sessionArgument"}` | 201 with `exposedAs` and `securityDefiner`; 400 with the reason if not trackable; 409 if already tracked |
| DELETE | `tracked-functions/{schema.function}` | 204 (its function permissions go with it), 404 if absent |
| PUT | `function-permissions/{schema.function}/roles/{role}` | 200, 400 if the function is not tracked |
| DELETE | `function-permissions/{schema.function}/roles/{role}` | 204, 404 if absent |

Every write publishes `policies.{projectId}.changed` (kind `permission` or `function`).

**Validation.** Table and function keys are `schema.name` in lower-case identifiers; roles match
`^[a-z][a-z0-9_]{0,62}$` and are never `service`. Each operation takes only its own keys — select:
`filter`, `columns`, `limit`, `allowAggregations`; insert: `check`, `columns`, `set`; update:
`filter`, `check`, `columns`, `set`; delete: `filter` (`filter`/`check` and `columns` required; an update without `check` is a 400, use `{}` to allow any new values).
Expressions follow the Hasura grammar, at most 16 deep and 200 nodes. On a project served from its
database, the table, columns and relationship names are checked against the live schema (400 with the
engine's `permission_invalid` reason); a DocumentDB project whose collections are declared is checked
against those instead, see below.

**Tracking a function** reads its live definition: procedures, aggregates, overloaded names and
functions not returning rows of a served table or view are refused; `exposedAs` is `MUTATION` for
`VOLATILE`, else `QUERY`; a `sessionArgument` must be a `json`/`jsonb` argument.

**Who may call a tracked function.** A role needs select on the function's return table, plus
either a function permission or, for a `QUERY` function tracked with `inferPermissions: true`
(the default), nothing more. So on an inferred query function a function permission adds nothing
and removing one changes nothing: to stop a role calling it, remove that role's select on the
return table, or track the function again with `inferPermissions: false`. `MUTATION` functions
always need the function permission. The MCP `set_db_function_permission` tool says so when a
revoke has no effect.

## DocumentDB projects (EXC-930)

Once a DocumentDB project has declared collections (`PUT documentdb/collections/`, Admin) the document
engine serves it, and the engine refuses a whole permission document at build time if one rule cannot
be enforced exactly: the project then answers 503 until someone finds the rule. So the control plane
judges both writes with the engine's own rules, and saves nothing that fails.

- **A permission** is `PUT permissions/tables/{database}.{collection}/roles/{role}/{operation}`, with the
  project's database name as the schema. It is refused with `422` and a message naming the collection
  (and field) when the collection is not declared, a column or field is not declared on it, or the rule
  is one the document engine cannot enforce: a row `limit`, `_not`, `_exists`, a relationship filter, a
  nested `_and`/`_or`, a session-variable comparison, a value of the wrong type for its field, a
  `_like` on a non-string field or with an unusable pattern, `_in` with a session variable, an update
  `check` that is missing, the id named in an update's `columns`, or a `set` on an undeclared field or
  the id. A select `columns` list must include `id`. The check reads only this project's declaration;
  another project's collections never count.
- **One collection** is switched on with `PUT documentdb/collections/{collection}` (`{"id":..., "fields":{...}}`,
  Admin) and off with `DELETE` on the same path. Switching on a collection that is on already is `409`
  and changes nothing. A new switch starts with no rule; switching off removes the collection's rules,
  for reading and writing. The first switch is `409` while the API serves SQL tables, views or tracked
  functions (tables an edge function once made in `nosql` count); it removes rules left over for tables that no
  longer exist.
- **Fields** of a live collection are changed with `PATCH documentdb/collections/{collection}` and
  `{"add":{name:type},"remove":[name]}` (Admin). It is applied to what is stored, so two callers do not
  undo each other; a name in both gets the new type, and adding a name that is declared with another
  type is `409`. Read rules are not changed: a rule with `"columns":"*"` covers an added field.
- **Who reads** a live collection is one call, `PUT documentdb/collections/{collection}/readers/` with
  `{"readers":"nobody"|"users"|"public"}` (Developer, like the rule routes). It replaces every `select`
  rule of the collection in one transaction; `nobody` removes them all. Write rules are left alone.
  `users` lets every signed-in user read every document. A secret key needs no rule.
- **Open subscriptions** are closed when something is taken away: a collection, a field or a relation,
  a retyped field, a switch off, or a rule change. Adding closes nobody.
- **A declaration** (`PUT documentdb/collections/`) is judged against the permissions already saved. If
  it would leave any saved rule the engine refuses (a collection removed while a rule still names it, a
  field removed or retyped under a rule, or a rule written for the project's SQL tables such as
  `public.orders`) it is refused with `422` naming each rule, and nothing is filed. **A declaration never
  edits permissions**: remove or correct the named rules (`DELETE` or `PUT permissions/tables/...`), then
  declare again. An empty declaration `[]` serves no documents, so it leaves the rules alone, and a later
  first declaration by this route brings them back into force. (Switching one collection off, or the first
  switch of one, does remove rules, as above.)
- With the feature off, or before any collection is declared, the project is served from its database and
  the live-schema check above applies.

On a DocumentDB project with the feature on, a permission is checked and stored under the project lease
that a declaration also takes (the database check too, before anything is declared), so a declaration
cannot land between the check and the save. A write that meets a running lease operation (a declaration,
a Mongo user change) or a project that is not active answers `409`; retry it. The feature flag decides: with it off, nothing here applies, and rules saved
meanwhile are judged only when they are next written, so check the saved rules before turning it on.

The cases both sides must agree on are `server-go/internal/docperm/testdata/engine_cases.json`. Each was
replayed against the engine's translator when it was written; there is no automatic replay in the engine
repository yet, so replay them by hand when the engine's rules change. The check is a port of the
engine's, and where it differs it is stricter (for example a number written with a decimal point or an
exponent is refused for an int or long field).

## Only store

Permissions are the only access store the engine enforces. The row policies, column policies,
table grants and the `EXCALIBASE_EXPOSURE_ENFORCED` switch that came before them are gone
(EXC-400, migration 000066): there is no route for them and no setting that turns permissions off.
