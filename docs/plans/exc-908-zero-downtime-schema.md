# EXC-908: zero-downtime schema changes for customers (plan)

Status: plan only, no product code. Written 2026-12-08 against main at 4c81825d.

## 1. Finding first: most of the epic already shipped

The ticket lists five pieces. Reading main shows four are built and one is partly built, under
the tickets EXC-932..936. This plan is therefore a gap plan, not a build-from-zero plan.

| Ticket piece | State on main | Where |
|---|---|---|
| Guide per database | Done | `docs/schema-changes-postgres.md`, `docs/schema-changes-mysql.md` (#768); linked from the "table is busy" answer (`server-go/internal/schema/ddl_lock.go`) |
| Safe defaults (lock timeout) | Done for SQL editor, table/column/index/function/trigger/policy/extension editors, row editor, MCP `execute_sql`, `/ddl` | `server-go/internal/schema/ddl_lock.go`, `ddl_lock_exec.go`, `introspector.go:169-235`; env `EXCALIBASE_SQL_LOCK_TIMEOUT_MS` default 5 s (`internal/config/config.go:773,857`). The pool itself also carries `statement_timeout` and `lock_timeout` (`internal/projectdb/opener.go:216`). MySQL sets `lock_wait_timeout` and `innodb_lock_wait_timeout` (`internal/projectdb/mysql.go:121-122`) |
| Migration checker | Done for `/query`, `/ddl`, `/check`, MCP `execute_sql` (`check_only`). Rules are regex over a masked script, not a parser | `server-go/internal/migrationcheck/{finding,postgres,mysql,mask}.go` (922 lines); handler `internal/handler/schema_query.go:30-103`; MCP `internal/mcpserver/tools_database.go:43-82,127`; Studio `frontend/src/components/sql/SqlAdvicePanel.tsx`, `hooks/useSchemaQuery.ts:14-17` (#784) |
| Batched backfill helper | Done, dark behind `FEATURE_BACKFILL` | `server-go/internal/backfill/*` (#787), routes `routepolicy/routes_schema.go:85-87`, MCP `mcpserver/tools_backfill.go:31-37`, Studio `components/sql/BackfillPanel.tsx`, `SqlEditorV2.tsx:71,220` |
| GraphQL/REST API diff | Done: SQL scripts (`internal/apidiff`, `handler/schema_apidiff.go`) and structured table editor changes (`POST /api-impact`, #843; Studio `components/tables/ApiImpactPanel.tsx`) | `routepolicy/routes_schema.go:95` |

How DDL runs today: Studio and MCP send SQL to `/api/schema/{projectId}/query` or `/ddl`
(`routes_schema.go:92`; handler `schema_query.go`). It runs on the project's own pool, as the
project's owner role (credentials from the vault via `internal/projectdb/opener.go`), under
`statement_timeout` and `lock_timeout`; a lock timeout is retried only for a single safe statement, then
answered as "the table is busy" with the guide link. The checker and API diff only read: they take the
script text and a catalogue snapshot, and never execute (`apidiff/check.go`: "reads nothing but its arguments").

The engine (Micronaut, excalibase-graphql) is not involved. The control plane computes GraphQL names itself
(`internal/graphqlnames`, a port of the engine's naming) and reads columns and keys through its own catalogue
code, so there is no schema-diff code in the engine to reuse and none is needed.

## 2. The real gaps

1. **`apply_migration` and `POST /api/provision/{id}/migrations/` are unchecked.** `internal/service/migration.go`
   does not import `migrationcheck`. The path the MCP docs tell agents to use for DDL gets the lock timeout but no
   advice and no API-impact note. This is the biggest gap for the "API and MCP" part of the ticket.
2. **Rule coverage is thin.** Postgres has six rules: CREATE INDEX without CONCURRENTLY, ADD CHECK/FK without NOT VALID,
   ADD COLUMN with volatile default / identity / serial / stored generated, ALTER TYPE, SET NOT NULL, drop/rename
   (`postgres.go:32-40`). MySQL has three: ALGORITHM unnamed, AUTO_INCREMENT/FULLTEXT, drop/rename/change
   (`mysql.go:19-41`). Nothing reads ADD UNIQUE / PRIMARY KEY, DROP INDEX, VACUUM FULL, CLUSTER, REINDEX, TRUNCATE,
   LOCK TABLE, enum changes, partition attach/detach, or a big UPDATE / DELETE.
3. **Regex, not a parser.** `hasTopLevelComma` and string masking cover the common cases, and every rule that
   cannot rewrite safely returns no `safeSql`. A parser would remove the "cannot tell" cases and allow rewrites in
   multi-action ALTERs. Whether that is worth a cgo dependency is a measurement question (story 4).
4. **MCP has no structured API-impact tool.** Studio's table editor has `/api-impact`; an agent can only get API
   impact by sending SQL to `check_only`.
5. **Backfill stays dark** and the checker does not point at it: a flagged big `UPDATE` or the "add column, fill,
   then constrain" follow-up does not say "use the backfill".
6. **Nothing stops a run.** Advice is advisory by design (`finding.go` header). Whether MCP may refuse a flagged
   statement without a confirmation is an owner decision (section 6).

## 3. Pieces: story, UX, response shape, split, security, tests

### 3.1 Checker on migrations (gap 1)
- Story: as a developer using an AI tool, when it calls `apply_migration` with `CREATE INDEX users_email ON users(email)`
  I am told it blocks writes and shown the CONCURRENTLY version, before it commits to migration history.
- UX: Wherever Studio applies a migration it reuses the "Before this runs" panel (`SqlAdvicePanel`); which Studio screen applies migrations was not traced here and is the first RED test of the Studio PR. MCP answer gains
  `advice` and `safeQuery`, as `execute_sql` has (`tools_database.go:127-129`). Response shape is the existing
  `Finding` (`code, severity, message, statement, safeSql, followUp, graphql[], rest[], runOutsideTransaction`).
  Apply still runs as written unless the caller passes the safe version; advice is returned with the result.
  A new `check_only` on `apply_migration` runs nothing.
- Split: platform only (Go service + handler + MCP + Studio). Engine untouched.
- Security: the checker never runs SQL; `check_only` takes the same route policy rung as `/check`
  (`authz.SchemaCheckChange`). Advice text never echoes catalogue data beyond table/column names the caller can already read.
- Tests. RED: service test where `ApplyMigration` with a flagged script returns advice; a wiring test that the MCP
  `apply_migration` schema has `check_only`; route policy row test. GREEN: call `adviceIn` from the migration path.
  REFACTOR: move `adviceIn` out of `SchemaHandler` into a small shared type both handlers use. Integration:
  real Postgres, migration still recorded exactly once.

### 3.2 More Postgres and MySQL rules (gap 2)
- Story: I run `ALTER TABLE orders ADD CONSTRAINT orders_ref_key UNIQUE (ref)` and am told it builds an index under
  a write lock, with the safe two-step version.
- UX: same panel, new `code` values; each with `safeSql`/`followUp` when the rewrite is mechanical, message only otherwise.
- Split: platform only.
- Security: pure functions over text, no execution. A hostile-script test (cost does not grow superlinearly, as
  `apidiff/hostile_test.go` does) is mandatory for every new regex.
- Tests: one table-driven case set per rule (RED first), plus a "does not fire" case for each rule (comments,
  strings, dollar quotes). Rules are listed in section 4.

### 3.3 Parser decision (gap 3)
- Story: as a maintainer I know whether to keep regexes or move to a real parser, from numbers.
- Work: collect a corpus (the repo's own migrations in `server-go/internal/storage/postgres/migrations`, the
  guide examples, the checker's test cases, public Rails/Django/Flyway-style migrations), run regex vs parser
  prototype, count false positives and negatives and rewrite coverage.
- Split: platform only. Output is a decision note plus the corpus as a test fixture; no dependency lands unless the numbers say so.
- Tests: the corpus becomes a golden test for whichever implementation wins.

### 3.4 MCP API-impact tool (gap 4)
- Story: an agent asks "what would renaming `users.email` break?" without writing SQL.
- UX: MCP tool `check_schema_change` taking the same list of structured changes as `/api-impact`; answer is
  `apidiff` findings (`kind, statement, table, column, summary, graphql[], rest[]`). Read-only, same rung as `/api-impact`.
- Split: platform only; routepolicy row and route-case test table updated.
- Tests: RED wiring test (tool exists, refused on a read-only token), GREEN delegate to the route, REFACTOR share the DTO with Studio's `api/apiImpact.ts` types.

### 3.5 Backfill hand-off and GA (gap 5)
- Story: the checker tells me "this UPDATE touches the whole table, run it as a backfill", and one click starts it.
- UX: new finding `bulk_write_locks_rows` for UPDATE/DELETE with no key-range WHERE on a table; Studio panel button
  "Run as backfill" fills `BackfillPanel` with the statement. MCP message names `start_backfill`.
- Split: platform only. The backfill runs as the project's owner role with a lock timeout per batch, key-range only,
  refuses `FROM/JOIN/RETURNING/LIMIT` etc. (`backfill/parse.go` `refusedWords`), generation-lease fenced
  (#787). No change to those limits.
- Security: no new run path; "Run as backfill" only pre-fills the form, the user still starts it. Turning
  `FEATURE_BACKFILL` on by default is an owner decision (section 6).
- Tests: RED finding test and Studio test for the button, GREEN wire, REFACTOR share the UPDATE detector with `backfill.ParseUpdate` so both read one grammar.

### 3.6 Guides
- The two guides exist. Work left: add the new rules' "how to do it safely" sections as 3.2 lands, one section per rule code,
  and link each finding to its anchor (a `guide` URL field on `Finding`). Done inside the stories that add the rule, not as a separate docs phase.

## 4. Checker rules

Exists now is marked (built). Everything else is proposed. Rules come from the Postgres explicit-locking and
ALTER TABLE docs and the MySQL 8.4 Online DDL tables (the existing MySQL guide already cites them); every rule's
message must be checked against those pages when written.

Postgres
| Code | Statement | Why | Safe version |
|---|---|---|---|
| index_locks_writes (built) | CREATE INDEX without CONCURRENTLY | blocks writes | `CONCURRENTLY`, outside a transaction |
| constraint_scans_table (built) | ADD CHECK / FOREIGN KEY without NOT VALID | scan under lock | `NOT VALID`, then `VALIDATE CONSTRAINT` |
| column_rewrites_table (built) | ADD COLUMN with volatile default, identity, serial, stored generated | table rewrite | add plain, backfill, constrain |
| type_change_rewrites_table (built) | ALTER COLUMN TYPE | rewrite | new column, copy in batches, switch, drop |
| not_null_scans_table (built) | SET NOT NULL | scan under ACCESS EXCLUSIVE | CHECK ... NOT VALID, validate, SET NOT NULL, drop check (PG 12+) |
| breaks_the_application (built) | DROP / RENAME column, table; DROP TABLE | breaks clients | expand, migrate, contract |
| unique_builds_index_under_lock | ADD UNIQUE / ADD PRIMARY KEY | index build blocks writes | `CREATE UNIQUE INDEX CONCURRENTLY`, then `ADD CONSTRAINT ... USING INDEX` |
| add_not_null_column_no_default | ADD COLUMN ... NOT NULL without default | fails on non-empty tables | add nullable, backfill, SET NOT NULL path |
| drop_index_blocks | DROP INDEX without CONCURRENTLY | brief ACCESS EXCLUSIVE, queues behind long reads | `DROP INDEX CONCURRENTLY` |
| rewrite_maintenance | VACUUM FULL, CLUSTER, REINDEX without CONCURRENTLY | rewrite or write lock | `REINDEX ... CONCURRENTLY` (PG 12+); pg_repack is not available to customers |
| truncate_or_lock_table | TRUNCATE, LOCK TABLE | ACCESS EXCLUSIVE | message only |
| enum_value_in_transaction | ALTER TYPE ... ADD VALUE in a multi-statement script | value unusable until commit on older versions | run alone |
| partition_attach_scans | ATTACH PARTITION without matching CHECK | scan under lock | add CHECK NOT VALID/validate first |
| bulk_write_locks_rows | UPDATE or DELETE without a key-range WHERE | long row locks, bloat | batched backfill (story 3.5) |
| lock_timeout_overridden | `SET lock_timeout = 0` in the script | removes the platform's guard | message only |
| fk_on_hot_table | ADD FOREIGN KEY also takes a lock on the referenced table | SHARE ROW EXCLUSIVE both sides | NOT VALID path (built), name both tables |

MySQL (InnoDB, 8.x)
| Code | Statement | Why | Safe version |
|---|---|---|---|
| mysql_algorithm_unnamed (built) | ALTER without ALGORITHM | may copy | add `ALGORITHM=INSTANT` or `INPLACE, LOCK=NONE` so MySQL refuses instead of copying |
| mysql_blocks_writes (built) | AUTO_INCREMENT column, FULLTEXT index | needs shared lock | message only |
| breaks_the_application (built) | DROP, RENAME, CHANGE column; DROP TABLE | breaks clients | expand, migrate, contract |
| mysql_type_change_copies | MODIFY / CHANGE to another type or length across a size class | table copy, writes blocked | new column, backfill, switch |
| mysql_primary_key_rebuild | DROP / ADD PRIMARY KEY | rebuilds table | `ALGORITHM=INPLACE` only when listed as in-place, else message |
| mysql_charset_convert | CONVERT TO CHARACTER SET, change table charset | copy | message, offline tool |
| mysql_lock_none_refused | ADD FULLTEXT, change that cannot take `LOCK=NONE` | named LOCK=NONE makes MySQL refuse | drop the LOCK clause or run off-peak |
| mysql_optimize_table | OPTIMIZE TABLE, ALTER ... FORCE | rebuild | message |
| mysql_fk_checks_off | `SET foreign_key_checks=0` in a script | skips validation, ADD FK copies | message |
| mysql_bulk_write | UPDATE/DELETE without key range | long locks | batched backfill (MySQL is supported by the backfill) |

## 5. Parsing approach and libraries

Today: a lexer that masks comments, strings and dollar quotes, then regexes on one statement (`mask.go`, `postgres.go`).
It is dependency-free, pure Go, fast and hard to crash, and has been hostile-tested. Weakness: multi-action ALTERs
and unusual quoting get "no rewrite offered", never a wrong run, because the checker only advises.

Option A (recommended start): keep it, add the rules in section 4, build the corpus in story 4. Zero new dependencies.
Option B: a real parser.
- Postgres: `github.com/pganalyze/pg_query_go` wraps libpg_query, the actual Postgres parser. Licence BSD-3-Clause (repo
  licence as reported by GitHub on 2026-12-08; libpg_query carries the PostgreSQL licence for the copied Postgres source,
  also permissive). Needs cgo, so the Go control-plane build, the lint image and the cross-compile story change. Last push 2026-11-25. Whether the current
  server build is CGO-free was not verified here; story 4 checks it.
- MySQL: `github.com/pingcap/tidb/pkg/parser` (Apache-2.0, pure Go, MySQL-dialect, actively maintained) or `vitess.io/vitess/go/vt/sqlparser`
  (Apache-2.0, pure Go, larger dependency tree). `xwb1989/sqlparser` is Apache-2.0 but not touched since 2022: do not use.
- Pure-Go Postgres option: `auxten/postgresql-parser` (Apache-2.0, extracted from CockroachDB, lags Postgres syntax): a fallback if cgo is refused.
- A parser must stay read-only: parse, never execute, with a size cap and a timeout on the input. Parser crashes
  (panics) are recovered and become a "could not read this statement" note, as `api_unchecked` does today (`schema_apidiff.go:20`).
- Licence check before adding any: run the repo's existing dependency licence scan and have the owner approve the
  list; verify each transitive dependency, not only the root module.

## 6. Child tickets (Stories, each at most 3 PRs)

Order and dependencies. No story needs a new flag unless stated: advice is read-only and has been always on since #784.

| # | Title | PRs | Depends on | Flag |
|---|---|---|---|---|
| 1 | Check migrations before apply_migration and the migrations API run them | 2 (service+handler+MCP; Studio panel) | none | none |
| 2 | Postgres checker covers unique/primary keys, drop index, rewrite maintenance, truncate, enums | 2-3 | none, parallel to 1 | none |
| 3 | MySQL checker covers type changes, primary key, charset, optimize, FK checks | 2 | none | none |
| 4 | Measure regex checker against a parser on a real migration corpus | 1-2 | 2 and 3 land first so the comparison is fair | none |
| 5 | MCP tool to ask what a structured schema change breaks | 1 | none | none (read-only, same rung as `/api-impact`) |
| 6 | Checker offers a batched backfill for big UPDATE and DELETE | 2 | 2, 3; backfill must be reachable | `FEATURE_BACKFILL` (exists, dark; stays dark until story 7) |
| 7 | Turn backfill on by default and add its guide section | 1 | 6 and a restart/lease soak result | removes `FEATURE_BACKFILL` dark gate; owner decision |
| 8 | Optional: refuse flagged statements from MCP unless confirmed | 2 | 1, owner decision | new flag, risky refusal |

Order: 1, 2, 3 in parallel; 5 any time; 4 after 2+3; 6 after 4's decision (the parser may change how the UPDATE is detected); 7 and 8 last.
Each story's phases are RED, GREEN, REFACTOR inside the story; none ends with a separate "tests and docs" phase, and
each rule's guide section ships with the rule.

## 7. Impact

- Users: developers using Studio's SQL editor and migrations, AI tools through MCP. Advice appears more often once
  rules grow; every finding is skippable ("Run anyway"), so no one is blocked unless story 8 is chosen.
- Repos: platform repo only (`server-go`, `frontend`, `docs`). No engine, chart, service or SDK change.
- Cost: no infrastructure cost. A cgo parser (option B) adds build time and a container base-image consideration.
- Risks: (a) a false positive trains users to click "Run anyway"; the "does not fire" tests and the corpus guard this.
  (b) a wrong safe rewrite is worse than none: rewrites ship only when mechanical, each with an integration test on real
  Postgres and MySQL. (c) the GraphQL names are a Go port of the engine's naming (`graphqlnames`); if the engine changes
  naming, API impact lists wrong names. A cross-repo golden test is cheap and worth adding in story 5. (d) regex
  complexity: every new pattern gets the hostile-input cost test.
- Open questions for the owner:
  1. Should MCP be allowed to refuse a flagged statement until the agent confirms (story 8), or stay advisory only?
  2. Is a cgo dependency acceptable for a Postgres parser, if story 4 shows regexes miss too much?
  3. Turn `FEATURE_BACKFILL` on by default once story 7 passes?
