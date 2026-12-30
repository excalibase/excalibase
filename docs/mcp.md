# MCP for coding tools

Excalibase serves an MCP endpoint (streamable HTTP) at `https://<studio host>/mcp`
(`https://app.excalibase.io/mcp` on the hosted platform). AI coding tools use it to
read the schema, run SQL and migrations, generate types, set API permissions, deploy
functions and apps, and read logs (ADR 0037, decision 6).

MCP, `GET /api/schema/{projectId}/query`, the AI activity feed and the
deploy-by-image and CI tools are always on (the `FEATURE_MCP` and
`FEATURE_PIPELINE` switches were removed in EXC-902).

## Authentication

Send a personal access token in `Authorization: Bearer <token>`; with `FEATURE_ACCESSKEYS` on, that is an access key,
`Bearer <accessKeyId>.<secretAccessKey>` (OPERATOR.md, section 1.1). Sign-in sessions,
cookies, service tokens and service account keys are refused. Studio's "Connect your AI tool" page mints a
token bound to one project.

Two query parameters can only narrow what the token allows:

| Parameter | Effect |
|---|---|
| `read_only=true` | No write tool is offered; `execute_sql` runs one statement in a read-only transaction on a connection that is closed afterwards, and refuses functions that act outside it (`pg_terminate_backend`, `dblink*`, `lo_*`, `pg_notify`, ...). A token with only the `read` scope is always read-only. |
| `project=<id>` | Every tool acts on that project only. A token bound to another project is refused. |

A URL that asks for more than the token allows (another project, a malformed value) still
connects, but every tool call answers why it is refused and reaches nothing: some clients hide
a refused connection's reason from the user.

## How a tool is authorized

A tool is an in-process request through the same API routes Studio calls, carrying
the caller's token (narrowed as above). The caller's access (the org role, or the access
policies once `FEATURE_IAMENFORCE` is on; see [docs/iam.md](iam.md)), project access, token
scopes and the route authorization table apply unchanged: a viewer cannot apply a migration
through MCP any more than through Studio. Every call is audited with the tool name,
the token, the project and the outcome; arguments (SQL, secrets) are not kept, and
read-only SQL is masked in the access log. A call whose arguments fail the tool's
input schema is refused before it runs and is not audited.

MCP never creates or deletes a project container (it can list them and add a database to one), and never offers members and roles, tiers, changes to sign-in
providers (it can read sign-in settings and providers, never their secrets), backups and restores, credential reads or rotation, or token minting.
`create_publishable_key` makes only publishable SDK keys, which ship inside client
apps and grant what the anon role grants. The one exception to "no token minting" is `FEATURE_IAM`, which is
off in production: with it on, `create_service_account_key` makes a service account's key (below).

## Destructive tools ask twice

Seven tools destroy something that cannot be brought back: `delete_app`, `delete_function`,
`delete_site`, `delete_function_secret`, `revoke_publishable_key`, `revoke_s3_key` and
`promote_read_replica`. Each
takes an optional `confirmation_token`.

1. A call without it deletes nothing. It reads the target (so a target that is not there is refused here) and answers `confirmationRequired: true`, `wouldDelete` (what
   would be destroyed), `confirmationToken` and `expiresInSeconds` (300).
2. The same call with that token destroys it.

A token is random and kept in the platform's memory as a hash. It is bound to the caller (the user and
the personal access token of the connection), the tool and the exact target (project and object id),
works once, and expires after five minutes. A token presented for another target, tool or project, or a
second time, or after it expired, is refused and is spent; one presented by another caller is refused and
left alone for its owner. Each user may hold 30 waiting tokens (10,000 in all); expired ones are dropped on every new request. A restart of the platform drops every token: ask again. The audit entry of the
first call says `confirmation: requested`, the second `confirmed`; Studio's AI activity shows the first
as "Waiting for confirmation".

The confirmation is always on (the `FEATURE_MCPCONFIRM` switch was removed in
EXC-902). The call still has to pass the route's own authorization
(Developer, and the token's write scope) on the call that deletes.

Not covered: `execute_sql` and `apply_migration` (a statement can drop a table; telling a destructive
statement from a safe one is not reliable), `test_api_request` with `DELETE` (it deletes rows of the project's
data API as the caller's end user), and tools that remove something a push, a deploy or a single call puts
back (`remove_cors_origin`, `remove_app_domain`, `remove_site_domain`, `remove_site_preview`,
`disconnect_app_repo`, `disconnect_site_repo`, `set_permission` with `remove`, `set_realtime`). Keep a client on
`read_only=true` to stop the first group.

`set_database_copies` also asks twice, only when it would grow a MySQL database: that cannot be undone and pauses
writes. The first call changes nothing and returns `confirmationRequired`, `wouldDo` and a `confirmationToken` for
that project and number of copies.

## Policies and service accounts (`FEATURE_IAM`)

`FEATURE_IAM` is off in production. While it is off, none of the tools below is offered. With it on, a connection
that is not read-only and not limited to one project has 16 tools for an org's access policies and service
accounts: five for policies (`list_iam_policies`, `get_iam_policy`, `create_iam_policy`, `edit_iam_policy`,
`delete_iam_policy`) and eleven for service accounts, their keys and their policies. They need Admin on the org.
Every tool that changes something asks twice, always: the first call changes nothing and returns
`confirmationRequired`, `wouldDo` and a `confirmationToken` that works once for five minutes, for that exact
request; the agent asks the user, then calls again with `confirmation_token`. The tools, the routes and the
actions they need are in [docs/iam.md](iam.md#mcp-tools). A service account key is not accepted on `/mcp`.

## Schema change advice

`execute_sql` reads each statement for what it would lock or break and says so in its answer:
`advice` lists the findings (`code`, `severity`, `message`, `statement`, and where one exists `safeSql`
and `followUp`), and `safeQuery` is the script with the safer versions swapped in. It only advises: the
statement still runs as written. Pass `check_only: true` to get the advice without running anything. The same
fields come back from `POST /api/schema/{id}/query` and `POST /api/schema/{id}/ddl` (`advice`, `safeSql`);
`POST /api/schema/{id}/check` with `{"query": ...}` returns them and runs nothing. A script that holds other statements gets
no `safeQuery` when a safe version must run outside a transaction (`runOutsideTransaction`, such as `CONCURRENTLY`): run
that statement on its own. Studio's SQL editor holds a flagged schema change and offers "Use the safe version" or "Run anyway".

It flags, on Postgres: `CREATE INDEX` without `CONCURRENTLY`; `ADD CONSTRAINT` (check or foreign key) without
`NOT VALID`; `ADD COLUMN` with a volatile default, an identity or serial column or a stored generated column;
`ALTER COLUMN ... TYPE`; `SET NOT NULL`; `DROP COLUMN`, `DROP TABLE` and renames. On MySQL: an `ALTER TABLE` or
`CREATE INDEX` that does not name an `ALGORITHM`, adding an `AUTO_INCREMENT` column or a `FULLTEXT` index, `DROP TABLE`,
and `DROP`, `RENAME` or `CHANGE` of a column. The guides are `docs/schema-changes-postgres.md` and `docs/schema-changes-mysql.md`.

### `check_schema_change`

Ask what a change would break in the GraphQL and REST API before you make it. Pass `changes`, a list of
`{op, table, column?, newName?, dataType?}` where `op` is `drop_table`, `rename_table`, `drop_column`, `rename_column`,
`set_column_type`, `set_not_null` or `drop_default`. Nothing runs: it calls `POST /api/schema/{id}/api-impact`, which reads the
schema the API is generated from. The answer has `breaking`, `checked`, `findings` (the GraphQL fields in `graphql` and the
REST endpoints in `rest`, with `severity`; finding `statement` n is change n) and `plan`: one entry per change with its
severity and a safe sequence in `expand`, `migrate` and `contract`. `checked: false` means the schema could not be read, so
nothing is claimed either way. The tool needs a Developer and a write-capable token, like the route, so a read-only
connection is not offered it. It works on Postgres and MySQL projects.

An `UPDATE` or `DELETE` that nothing narrows (no `WHERE`, or one with no equality or `IN` list) is flagged `bulk_write_locks_rows`: it holds its
locks until it has gone through the whole table. While `FEATURE_BACKFILL` is on, an `UPDATE` the backfill helper accepts also carries
`backfill`, the request `start_backfill` takes (`{"sql": ..., "batchSize": 1000, "pauseMs": 0}`) prefilled from the statement. Nothing
runs it: Studio's SQL editor shows "Run as batched backfill", which opens the backfill panel with the statement for you to confirm, and an
agent passes the same values to `start_backfill`. With the feature off the finding is the plain warning, with no `backfill`. A `DELETE`
gets the warning only: the helper runs UPDATEs. `apply_migration` and `POST /api/provision/{id}/migrations/` carry the same offer in the migration's `advice`, and so do `execute_sql` and `POST /api/schema/{id}/query`, only when nothing ran (`check_only`, Studio's check before a run) or when the database server itself refused a script of one statement (a lock timeout, say), because only then did it not apply. After a statement ran, or when the run ended some other way (a lost connection, a cancelled or timed-out request), `advice` is the plain warning, with no `backfill` and no `safeQuery` for a script holding a bulk `UPDATE` or `DELETE`: running it again could apply the change twice. A script of several statements (MySQL DDL commits by itself; a Postgres script can hold its own `COMMIT`) may be partly applied, so it gets no offer either.

It also names the GraphQL fields and REST endpoints a change breaks (codes starting `api_`, with `graphql` and `rest`
lists): a dropped or renamed table or column, a changed GraphQL type, a newly required input and a relationship field
that goes away. A statement it cannot read comes back as an `api_unchecked` note, and nothing is claimed about it.
`/query`, `/ddl` and `/check` all return these, read from the schema as it is before anything runs; `/check` still runs nothing.
DDL that a function or procedure runs is invisible to the checker, so calling one is never checked.

## Tools

| Tool | Route |
|---|---|
| `list_projects` | `GET /api/provision/`; with `FEATURE_MULTI_DATABASE` on it also reads `GET /api/projects`, and a project that holds two or more databases lists each with its `database` name and `container`, plus a `note` telling the agent to confirm the name before any write |
| `get_project_info` | `GET /api/projects/{id}/info/`, `GET /api/projects/{id}/sdk-keys/`; also returns `restApi`, the REST surface below, and `endUserAuth`, the sign-in guide: it adds provider sign-in, emailed link or code, guest sign-in and account self-service while `FEATURE_AUTHOAUTH`, `FEATURE_AUTHOTP`, `FEATURE_AUTHGUEST` and `FEATURE_AUTHUSER` are on, and states that the token's `sub` is the account id (`email` carries the address); at two or more databases in the project it also names the `database` and `container` and carries the same `note` |
| `create_publishable_key` | `POST /api/projects/{id}/sdk-keys/` (publishable only) |
| `list_tables` | `GET /api/schema/{id}/tables` |
| `describe_table` | `GET /api/schema/{id}/tables/{t}/columns`, `.../indexes`, `GET /api/schema/{id}/relationships` |
| `get_graphql_schema` | the tables, columns and foreign keys the API is generated from, plus the introspection command |
| `generate_typescript_types` | `GET /api/schema/{id}/tables` and each table's columns |
| `execute_sql` | `POST /api/schema/{id}/query`; read-only: `GET /api/schema/{id}/query?sql=` |
| `check_schema_change` | `POST /api/schema/{id}/api-impact` (reads the catalogue, runs nothing) |
| `list_migrations` / `apply_migration` | `GET` / `POST /api/provision/{id}/migrations/`; the apply answer carries `advice` and `safeQuery` (same shape as `execute_sql`) and the migration still runs as written. A migration past 20 seconds runs in the background (`202`, status `RUNNING`): the tool reads `GET .../migrations/{migrationId}` every few seconds, until the call is 80 seconds old, and answers the final record, or the record still `RUNNING` with its id and a note (it keeps going: do not run it again), see [schema-changes-postgres.md](schema-changes-postgres.md) |
| `list_permissions` / `set_permission` | `GET /api/provision/{id}/permissions/`, `PUT`/`DELETE .../permissions/tables/{t}/roles/{r}/{op}`; counting rows needs `allowAggregations` |
| `list_functions` / `deploy_function` / `set_function_secret` | `GET`/`POST /api/projects/{id}/functions/`, `POST .../functions/secrets` |
| `list_shared_variables` / `set_shared_variable` / `delete_shared_variable` | `GET /api/projects/{id}/shared-variables/` (names only: a value is dropped before it reaches the tool), `PUT`/`DELETE .../shared-variables/{name}`; an app uses one with `${{ shared.NAME }}`, see [shared-variables.md](shared-variables.md); `set_shared_variable` takes the value through the conversation, so Studio is the place for a real secret |
| `list_apps` / `deploy_app` / `get_deploy_status` | `GET /api/projects/{id}/apps/` (+ `.../apps/{app}/deploys?limit=1` to report `NOT_DEPLOYED`); `POST .../apps/{app}/deploy` (a private-registry image needs its credential saved in Studio: a refusal names the registry and where to add it; where the pipeline flag is off, the image is stored with `PATCH` and the app deployed bodyless) with `{image, commitSha}` or empty to run the app's own image, pinned to its digest either way when the registry is public (the result's `unpinned` says when it is not); `GET .../apps/{app}/` + `.../deploys` or `.../deploys/{deployId}`; `state` is "rolling out" during a rollout and "succeeded" only once the app URL answers an HTTP probe (3 s), else "running, URL not answering yet" with the reason |
| `create_app` | `POST /api/projects/{id}/apps/` (Studio's plan limits apply). The app's own origin is allowed by its first deploy, and deleting the app removes it ([project-cors.md](project-cors.md)) |
| `promote_read_replica` | (dark behind FEATURE_READREPLICAS) `GET /api/provision/{id}/replicas/` to describe the replica and its lag, then `POST .../replicas/{replica}/promote`, which answers `202` with the state and a poll hint; admin role; one way; asks twice (see above) |
| `get_read_replica_promotion` | (dark behind FEATURE_READREPLICAS) `GET .../replicas/{replica}/promotion`: pending, running, done, or failed with a message; read-only |
| `list_project_containers` | (dark behind FEATURE_PROJECTCONTAINERS) `GET /api/projects`: every project container of the caller's orgs; refused on a connection limited to one project, because the route lists the whole org; read-only |
| `list_project_services` | (dark behind FEATURE_PROJECTCONTAINERS) `GET /api/projects/{prj}/services`: the container's databases, apps and sites with kind, id, name and status; read-only |
| `add_project_database` | (dark behind FEATURE_PROJECTCONTAINERS) `POST /api/projects/{prj}/databases` with `Prefer: respond-async`: owner or admin of the org only (the route decides; the tool is not offered to a read-only connection and refuses a connection limited to one project before calling); answers at once with the database provisioning and a hint to poll `list_project_services`; the owner password is dropped from the answer, never sent to a model |
| `update_app` / `delete_app` | `GET` then `PATCH /api/projects/{id}/apps/{app}/` at the version read (`If-Match`; env is merged by name, secrets kept as stored); `PUT /api/projects/{id}/app-network/` for the private-network switch (admin); `DELETE .../apps/{app}/` removes only that app and its CORS origin; an app with a disk is refused; asks twice (see above). An app's disk has no backup and lives on one server |
| `test_auth_flow` | `GET /api/projects/{id}/info/`, then one register or password sign-in against the project's own auth API with a test account the caller gives; reports status, outcome and the userId and role claims, never the password or a token; with `origin` the CORS preflight is checked first |
| `get_logs` | Offered only to a write-capable connection: logs can hold what an app printed or a statement's values, so the API refuses a read-only token and a read-only connection does not list the tool. database: `GET /api/provision/{id}/logs` (optional `query`, and `since` 1h/6h/24h/7d); app: `.../apps/{a}/logs`; function: `.../functions/{f}/logs`. A log backend that does not answer gives "not available", never its address |
| `get_slow_queries` | `GET /api/provision/{id}/slow-queries/?sort=total\|mean&limit=N`: the project's own normalized statements. Reset and turning statistics on stay in Studio |
| `get_running_queries` | `GET /api/provision/{id}/activity/`: the project's own sessions (running first, 200 at most with the total), what each waits for, and who blocks whom; statement text is normalized and only shown when query statistics hold it; PostgreSQL only, MySQL is not covered; offered only while `FEATURE_QUERYACTIVITY` is on. Cancelling a statement stays in Studio, never over MCP |
| `start_backfill` | `POST /api/schema/{id}/backfills`: run one UPDATE over a big table in primary-key batches (each batch commits alone, a busy lock is waited out, the run can be stopped and continued); offered only while `FEATURE_BACKFILL` is on |
| `list_backfills` | `GET /api/schema/{id}/backfills[/{job}]`: status, rows done and progress; offered only while `FEATURE_BACKFILL` is on |
| `stop_backfill` | `POST /api/schema/{id}/backfills/{job}/stop`: stop after the current batch; offered only while `FEATURE_BACKFILL` is on |
| `continue_backfill` | `POST /api/schema/{id}/backfills/{job}/continue`: run a stopped or failed backfill from its last committed batch; offered only while `FEATURE_BACKFILL` is on |
| `get_request_metrics` | `GET /api/provision/{id}/requests?range=`: request, error and latency charts |
| `get_metrics` | `GET .../metrics/current` and, with `history`, `.../metrics/history?limit=N`; on a single host also `GET /api/projects/{id}/containers/metrics` (the project's own containers on a single host: state, health, CPU, memory, network; samples over `container_range`). A platform that does not report them leaves a `containersNote` and the database answer whole. A project with no database (409 or 404 from the database route) still gets its containers, with a `databaseNote` |
| `list_alerts` | `GET /api/alerts/project/{id}/` |
| `get_database_info` | `GET /api/provision/{id}/cluster`: disk, size, plan, settings (Postgres and MySQL on Kubernetes; a single host is refused) |
| `get_db_endpoint` | `GET /api/projects/{id}/db-endpoint/`: host, port, CA and one connection string (`connectionString`, `<password>` in place of the password), none while the public port is closed; a verifying string names `<projectId>-ca.crt`, where `caCertificate` is to be saved; opening the port stays in Studio |
| `get_db_read_address` | `GET /api/projects/{id}/db-read-address/`; offered only while `FEATURE_DBREADADDRESS` is on |
| `get_db_bans` | `GET /api/projects/{id}/db-endpoint/bans/`; the addresses blocked at the public database port; offered only while `FEATURE_DBGUARD` is on; blocking and lifting stay in Studio |
| `get_auth_settings` | `GET .../auth-settings/`, plus `.../auth-providers/` while `FEATURE_AUTHOAUTH` is on: how end users may sign in; secrets never; every write stays in Studio |
| `test_api_request` | `GET /api/projects/{id}/info/`, then one request to the project's own data API (below) |
| `get_dockerfile_template` | none: Dockerfiles for node, nextjs, vite, python, go, java |
| `list_sites` / `create_site` / `delete_site` | `GET`/`POST /api/projects/{id}/sites/`, `DELETE .../sites/{site}/`. Sites serve built files from the CDN (ADR 0043); the site's origin joins the project's CORS list on its first deploy |
| `deploy_site` | `POST .../sites/{site}/deploy?label=` with the archive as the raw body, then `GET .../sites/{site}/` for its URL. The tool takes the build output as a base64 gzipped tar (`tar czf - -C dist . \| base64`), at most 1 MiB before encoding so it fits one MCP message; the route and the sites service check it exactly as an upload from CI. A bigger build goes up from CI or a shell (`get_ci_snippet` with `kind: site`) |
| `list_site_deploys` / `rollback_site` | `GET .../sites/{site}/deploys`; `POST .../sites/{site}/deploys/{deploy}/rollback` |
| `list_site_variables` / `set_site_variable` / `delete_site_variable` | `GET .../sites/{site}/env` (plain values as written; a `${{ shared.NAME }}` reference is not resolved), `PUT`/`DELETE .../sites/{site}/env/{name}`; server sites only, Developer and above; one variable at a time, the others are kept; the next deploy or rollback applies it. `set_site_variable` takes the value through the conversation, so a secret goes in by reference to a shared variable or in Studio. Build variables stay on `connect_site_repo` |
| `list_site_domains` / `add_site_domain` / `check_site_domain` / `remove_site_domain` | `GET`/`POST .../sites/{site}/domains`, `POST .../sites/{site}/domains/{domain}/refresh`, `DELETE .../sites/{site}/domains/{domain}`. Adding only claims the name and answers the DNS records to add: a CNAME to the zone's target and a TXT record at `_excalibase-challenge.<host>` proving control (plus Cloudflare's TXT records with `txt` validation). The first check that sees the TXT record creates the domain on the user-content zone through Cloudflare for SaaS; it serves once Cloudflare reports it and its certificate active. Serving domains are checked again hourly and taken off when the TXT record, the CNAME or the certificate is gone. Adds and removes are limited to 6 an hour per project, and the zone holds at most `SITES_MAX_ZONE_HOSTNAMES` (default 90). The zone itself (fallback origin, routes) is never reachable through MCP |
| `connect_site_repo` / `list_site_builds` | `PUT .../sites/{site}/git` (left without `build_env`, the current build variables are read with `GET .../sites/{site}/git` and kept); refused for want of a GitHub sign-in, it tells the user to sign in from the site in Studio (the sign-in is bound to the browser that starts it, so MCP never starts one). `GET .../sites/{site}/builds`, or `.../builds/{build}` with the log (Developer and above). Git builds (EXC-354) are behind `SITES_GIT_BUILDS_ENABLED`; off, both answer not available and point to `deploy_site` or CI; single-host answers why |
| `disconnect_site_repo` / `rebuild_site` / `list_site_build_secrets` | `DELETE .../sites/{site}/git` (stops git builds, cancels queued builds, removes previews); `POST .../sites/{site}/builds` queues a build of the branch head (counts toward deploys per hour; the answer shows state and commit, not settings or log); `GET .../sites/build-secrets` lists secret names and whether builds read them, never values. Developer and above; same flag and single-host answers as the git tools above |
| `list_app_previews` / `set_app_preview_mode` / `remove_app_preview` | `GET .../apps/{app}/previews` (the previews with link, status, commit and expiry, the mode, and how many of the plan's previews the project uses; never the preview variables), `PUT .../apps/{app}/previews/mode` with `{"mode":"off"|"pull-requests"}` (Developer and above), `DELETE .../apps/{app}/previews/{preview}` (Developer and above; 409 while it is already being removed). Only while `FEATURE_APPPREVIEWS` is on. A pull request from a fork never gets a preview. Opt-ins, preview variables and secrets have no tool: they are an Admin's choice in Studio. See `docs/app-previews.md` |
| `set_app_secret` | `PUT .../apps/{app}/secrets/{name}` with `{"value"}`: stored in the project's vault, the variable points at it, the app reads it after its next deploy. No tool returns a value and the answer never echoes it, but an image that prints its environment can write it to the app's logs. The value passes through the conversation, so the description asks for Studio first. It reads the app first: a secret of that name is replaced (`replaced: true`), a literal or database-reference variable of that name is refused until `update_app` removes it. That guard stops accidents, not a misled agent: `update_app set_env` replaces a variable in one call. A reconnect of the same repository with `connect_app_repo` keeps the root directory, Dockerfile path and build arguments the call leaves out (`""` keeps, `"."` clears, `{}` clears the arguments); a different repository starts clean |
| `redeploy_app` | `POST .../apps/{app}/deploys/{deploy}/redeploy`: rolls an earlier deploy's frozen config out as a new deploy; the answer shows state and image, not the spec |
| `list_app_domains` / `add_app_domain` / `verify_app_domain` / `remove_app_domain` | `.../apps/{app}/domains/`: the CNAME target to add, then a check that routes the domain once it points at the app. Mounted only where `APP_DOMAIN_ISSUER` is set; otherwise the tools say so |
| `connect_app_repo` / `disconnect_app_repo` / `rebuild_app` / `list_app_builds` | `.../apps/{app}/git` and `.../builds`, `disconnect_app_repo` always (the route stays open with the flag off so a connection can be removed); the rest only while `FEATURE_APPGITBUILDS` is on. Build arguments are named, never echoed (their values can appear in build logs); the GitHub sign-in starts in Studio, never through MCP. Developer and above to change, build log Developer and above |
| `revoke_publishable_key` | `GET .../sdk-keys/` to find the key, then `DELETE .../sdk-keys/{id}`; refuses any key that is not a listed publishable one, so a secret key is only ever revoked in Studio; asks twice (see above) |
| `list_templates` | `GET .../app-templates/`: id, summary, apps, and the fit against the project's plan with refusals. Deploying one is not a tool, because its answer carries generated credentials readable once |
| `invoke_function` | Only while `FEATURE_FUNCTIONINVOKE` is on (off by default). `POST .../functions/{fn}/invoke`: one real run with an optional JSON body and no Authorization or Cookie header; returns the function's own status and text answer (shortened at 64 KiB on a character boundary). The flag is not a safeguard: code deployed with `deploy_function` can already read the project's function secrets and `EXCALIBASE_DB_URL` from its environment and return them through its error text or `get_logs`, so anyone who may deploy a function can read them; the flag only removes one convenient way of running that code. Paced like the probes (10 at once, then one every 2 seconds). A platform refusal is an error |
| `list_function_secrets` / `delete_function_secret` | `GET .../functions/secrets` (names only) and `DELETE .../functions/secrets/{key}`; the platform redeploys the functions but logs a failed redeploy without reporting it, so the answer also reads `.../functions/runtime/status` and warns when the runtime is not healthy. Setting one is `set_function_secret`. No secret-listing tool returns a value; deployed function code can read them (see `invoke_function`) |
| `list_storage_buckets` / `list_storage_objects` / `create_storage_bucket` / `set_bucket_access` | `GET/POST .../storage/buckets`, `GET .../storage/buckets/{bucket}/objects` (key, size, type; names are data), and `PUT .../buckets/{bucket}/access`. Buckets are created private. `set_bucket_access` refuses the `anon` and `guest` roles in any case or with spaces (a publishable key or a visitor would reach private files) and notes that a rule for `authenticated`, a scope and not a role, grants nobody and an empty rule set (it would remove all access); `own` is the folder `<userId>/`. Making a bucket public, uploads, downloads, deleting files and dropping a bucket stay in Studio |
| `get_ci_snippet` | `kind: app` (default): `GET .../apps/{app}/` for the app's image; renders the same GitHub Actions, GitLab CI, Jenkins or curl pipeline as Studio's pipeline page. `kind: site`: `GET .../sites/{site}/` when a site is named; the pipeline runs `npm ci` and `npm run build` in `context`, packs `output` (default `dist`) with `tar czf` and uploads it with one curl using the `EXCALIBASE_DEPLOY_TOKEN` CI secret: the site's deploy token, made by a Developer in Studio under the site's Deploy tokens and able to deploy only that site (EXC-620). MCP's own `deploy_site` keeps using the caller's personal access token |

Site writes need Developer or above, as on the HTTP routes. Where Sites is off (no Cloudflare
account configured, the default for Docker/Podman and self-hosted Kubernetes) every site tool
answers that Sites is not available on this install and points to a container
(`get_dockerfile_template`, `create_app`, `deploy_app`). Routing settings (`PATCH .../sites/{site}/`)
stay in Studio.

## The REST surface a page uses

`get_project_info` returns this as `restApi`, so a client does not need the engine's source.

- Table URL: `{base}/{projectId}/api/v1/{table}`, with `Authorization: Bearer <accessToken>` from the publishable-key exchange.
- Read: `select=id,title` (embed: `author(name)`), `order=created_at.desc`, `limit=20&offset=40` (limit defaults to 30 and is capped), or keyset `first=20&after=<value>`.
- Filters: `<column>=<op>.<value>` with `eq. neq. gt. gte. lt. lte. like. ilike. in.(a,b) is.null`, `not.` before any, and `or=(a.eq.1,b.gt.2)`.
- Writes: `POST` an object or an array; `PATCH` and `DELETE` need at least one filter; `Prefer: resolution=merge-duplicates` upserts one object.
- `Prefer: return=representation` returns written rows. `Prefer: count=exact` adds `pagination.total` and `Content-Range`.
- A list answers `{"data":[...]}`. With a count it answers `{"data":[...],"pagination":{"total","limit","offset"}}`. With `first`/`after` it answers `{"data":[...],"pageInfo":{"hasNextPage"}}`.
- **Counting rows needs `allowAggregations: true` on the role's select permission.** Without it, a request with `Prefer: count=exact` answers 403 `permission_denied` "Counting rows of ... is not permitted".

### Probing it: `test_api_request`

`test_api_request` sends one request the way a page does. With neither a key nor an access token it sends no credential at all, which runs as anon (ADR 0036). Otherwise it exchanges a publishable key (`esk_pub_...`, never a secret key) for the anon role's token, then calls REST or GraphQL with the page's query, `Prefer` and `Origin`. It returns the status, the CORS and count headers, and the body, cut at 8 KiB. Permissions, RLS and CORS apply as they do for the page.

The target is always `{data plane}/{projectId}/...`, built from the server's setting and the project id. The caller picks only the table, the query and the headers, redirects are not followed, and a GraphQL body is re-encoded before it is sent. When the browser check says an origin is blocked but it is already on the allowlist, the answer says to wait about a minute: CORS changes take that long to reach the data plane.

- A read-only connection sends only `GET`/`HEAD`, or GraphQL with no mutation.
- Each user gets 10 probes at once, then one every 2 seconds: every probe leaves from the platform's own address.
- The data plane is `MCP_DATA_PLANE_URL`, else an explicitly set `PUBLIC_BASE_URL`; with neither the tool answers that it is not available. An in-cluster `MCP_DATA_PLANE_URL` must be the same gateway the public edge uses, routing both `/auth/...` and `/{projectId}/...`, or the probe sees something different from a browser.
- It probes table REST and GraphQL only; `PUT`, `rpc/` and non-public schemas are not covered. `Prefer: tx=rollback` tries a REST write without keeping it; a document database refuses it, and `max-affected`, with 400 and writes nothing.

## Connecting a client

With the token in `EXCALIBASE_TOKEN`:

Claude Code

```sh
claude mcp add --transport http excalibase "https://app.excalibase.io/mcp?project=<id>" --header "Authorization: Bearer $EXCALIBASE_TOKEN"
```

Cursor, `.cursor/mcp.json`

```json
{ "mcpServers": { "excalibase": { "url": "https://app.excalibase.io/mcp?project=<id>", "headers": { "Authorization": "Bearer <token>" } } } }
```

Codex, `~/.codex/config.toml`

```toml
[mcp_servers.excalibase]
url = "https://app.excalibase.io/mcp?project=<id>"
bearer_token_env_var = "EXCALIBASE_TOKEN"
# codex exec cannot ask for approval: without this every write tool is refused client-side.
default_tools_approval_mode = "approve"
```

For a one-off run, the same settings go on the command line, for example
`codex exec -c 'mcp_servers.excalibase.url="..."' -c 'mcp_servers.excalibase.bearer_token_env_var="EXCALIBASE_TOKEN"' -c 'mcp_servers.excalibase.default_tools_approval_mode="approve"' "..."`.

Gemini CLI, `.gemini/settings.json`

```json
{ "mcpServers": { "excalibase": { "httpUrl": "https://app.excalibase.io/mcp?project=<id>", "headers": { "Authorization": "Bearer <token>" } } } }
```

Add `&read_only=true` to the URL for a read-only connection.

## Activity

Studio's AI Tools page (project, AI Tools) creates the token, shows the setup for
each client, and lists the project's MCP calls: tool, token name, time and result
(`GET /api/projects/{id}/ai-activity/`, Developer+). A call made with one of your
own tokens can be revoked from the list; another member's token id is never shown.

## More than one database per project (EXC-946)

With `FEATURE_MULTI_DATABASE` on, a project may hold several databases and every data tool takes the id of one of them, with no default. At two or more databases `list_projects` and `get_project_info` put the database's name beside its id, and the descriptions of `execute_sql`, `apply_migration`, `start_backfill` and `list_projects` tell the agent to confirm the name before a write. `execute_sql` and `apply_migration` answers echo `database` and `container` too, but that comes after the write; the check belongs before it. With one database, or the flag off, nothing changes and no extra read is made. `add_project_database` takes an optional `name` for the database: the first database leaves it out, every later one needs one, unique in the project. A Postgres add names its `postgres_version` (the platform chooses none); a MySQL add names none. It says, on a single host, that the databases of one project share one network (each still needs its own login); Kubernetes fences them.
