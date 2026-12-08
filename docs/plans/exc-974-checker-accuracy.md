# EXC-974: how accurate is the regex migration checker?

Measured 2026-12-08 against real migrations, with a real parser as the oracle. The question from the owner: is a cgo
parser needed? Short answer: no, not now.

## What was measured

The checker is `server-go/internal/migrationcheck` with the rules of #912 (Postgres), #913 (MySQL) and #915 (bulk
writes) applied, because those are the rules that will be on main. Each statement was read by the checker and by a
parser, and the parse tree was turned into the answer each rule should give ("oracle").

| | Postgres | MySQL |
|---|---|---|
| Parser (scratch program, not in our go.mod) | `pganalyze/pg_query_go` v6.2.5 (libpg_query, the Postgres parser itself) | `pingcap/tidb/pkg/parser` (a MySQL-dialect parser, so TiDB quirks apply) |
| Migration corpus | 1,417 files, 3,266 statements | 1,088 files, 2,043 statements |
| Syntax stress corpus | PostgreSQL regression tests: 140 files parsed (of 245; the rest hold deliberate syntax errors), 21,590 statements | none |

Migration corpus sources (clones under `/data/claude-scratch/exc974/corpus`, only `.sql` kept, not in the repo). Only files
that name their dialect were taken, so a dialect-less file is never read as the wrong engine:

| Source | Licence | Commit | PG files | MySQL files |
|---|---|---|---|---|
| ory/kratos | Apache-2.0 | b86338da04 | 455 | 519 |
| ory/hydra | Apache-2.0 | 4174065ffb | 317 | 342 |
| ory/keto | Apache-2.0 | f50b4892b3 | 152 | 169 |
| harness/gitness | Apache-2.0 | d25b7a1cef | 214 | - |
| supabase/storage | Apache-2.0 | 92afeca622 | 118 | - |
| supabase/auth | MIT | 0c8e2523a2 | 78 | - |
| temporalio/temporal | MIT | fb7a4a1f69 | 50 | 50 |
| umami-software/umami | MIT | 71b7be5424 | 27 | - |
| openfga/openfga | Apache-2.0 | d6e52d4f6b | 6 | 8 |
| postgres/postgres `src/test/regress/sql` | PostgreSQL licence | 5e63826006 | 245 (stress only) | - |

Ory dominates (78% of migration files; 95% of the MySQL ones), so the corpus leans toward Ory's style: many small files, one change each.

How to read the numbers: the oracle applies each rule's own definition to the parse tree, so this measures whether the
checker's text reading (the lexer, the regexes) agrees with a real parse. It does not say a rule's definition is the right
one. Rules with no real examples (below) are not measured by the migration corpora.

## Results

Before = the checker as it stands with #912, #913 and #915. After = with the fixes in this PR. Per rule, precision and
recall against the oracle; a rule not listed had no oracle positive.

| Rule | Positives (migrations) | Before: precision / recall | After |
|---|---|---|---|
| PG `breaks_the_application` | 349 | 100% / 99.4% (2 missed) | 100% / 100% |
| PG `column_rewrites_table` | 28 | 100% / 96.4% (1 missed) | 100% / 100% |
| PG `index_locks_writes` | 800 | 100% / 100% | 100% / 100% (294 of the 800 are on a table the same file created, now not flagged) |
| PG `constraint_scans_table` | 122 | 100% / 100% | 100% / 100% |
| PG `drop_index_blocks`, `not_null_scans_table`, `type_change_rewrites_table`, `unique_builds_index_under_lock`, `bulk_write_locks_rows` | 141, 61, 82, 17, 122 | 100% / 100% | 100% / 100% |
| MySQL `breaks_the_application` | 260 | 100% / 99.2% (2 missed) | 100% / 100% |
| MySQL `mysql_algorithm_unnamed` | 856 | 99.8% / 100% (2 false) | 100% / 100% |
| MySQL `type_change_copies`, `foreign_key_copies`, `primary_key_rebuild`, `blocks_writes`, `bulk_write_locks_rows` | 221, 73, 7, 8, 106 | 100% / 100% | 100% / 100% |

In the stress corpus (21,590 statements) two rules also had false positives before: `bulk_write_locks_rows` at 98.5% precision and
`column_rewrites_table` at 70%; both are 100% / 100% after. The same corpus holds the only real examples of 44 `ADD VALUE` enum cases,
22 reindex/vacuum/cluster and 60 truncate/lock statements, and the checker matched the parser on all of them.

The statement splitter agreed with the parser's statement count on every migration file (0 disagreements) and on all but 3 stress files.

## What was wrong

Every defect was a small reading problem, not a missing rule. Each is fixed here with a test that cites its source.

1. **`ALTER TABLE t DROP col` (no COLUMN keyword) was not a break**, on both engines. Found in temporalio/temporal (MIT),
   `cluster_metadata.sql`, Postgres and MySQL. Dropping a column is the break the checker exists for.
2. **An `ADD COLUMN` that is not the first action of an ALTER was not read.** supabase/auth (MIT)
   `20231117164230_add_id_pkey_identities.up.sql`: `drop constraint ..., add column id uuid default gen_random_uuid() primary key`
   rewrites the table and went unflagged.
3. **`ALTER COLUMN f ADD GENERATED ... AS IDENTITY` was taken for an identity column being added** (a false rewrite warning). It changes later inserts only
   (PostgreSQL regress `identity.sql`). Each added column is now read on its own action.
4. **A semicolon inside parentheses split a statement.** `CREATE RULE ... DO (delete ...; delete ...)` (PostgreSQL regress `copydml.sql`)
   produced a phantom DELETE, and shifted every later statement number by one.
5. **Noise, not error: locks on a table the script created.** 294 of 800 Postgres index warnings (37%), 4 of 122 constraint warnings
   and 192 of 856 MySQL ALTER warnings were for tables created earlier in the same migration. On Postgres that table is invisible to other sessions
   until the script commits; on MySQL it is brand new. Either way nothing can wait on it. The checker now drops lock findings for such a table
   and keeps breaking findings. `CREATE TABLE IF NOT EXISTS` does not count: it may name an existing table. A name with a
   schema and one without are never taken for the same table.

An oracle error was also found and fixed in the harness: `ALTER TYPE ... RENAME VALUE` is not an `ADD VALUE`.

## Where the checker has no rule

Counted from the Postgres migrations: 557 `ADD COLUMN` actions are silent, which is right for nearly all of them (a nullable column or a constant default is instant on
Postgres 11+). The one exception was `ADD COLUMN ... NOT NULL` with no default (8 cases here, all on tables not created in the same file): it
fails outright on a table with rows. That now has a rule, `add_not_null_column_no_default`, which offers the column without NOT NULL and the
CHECK ... NOT VALID, VALIDATE, SET NOT NULL steps. MySQL has no equivalent: it fills the rows with the type's implicit default, so the statement
does not fail. The other silent actions (`DROP CONSTRAINT` 56, `SET DEFAULT` 27, `DROP NOT NULL` 27, `VALIDATE CONSTRAINT` 4, row-level security 6) are short locks.

Not measured, for lack of real examples: MySQL `CONVERT TO CHARACTER SET` and `OPTIMIZE TABLE` (0 positives), and Postgres
enum, truncate, lock, vacuum and reindex rules in real migrations (they appear only in the stress corpus).

## What each parser costs

| | pg_query_go | tidb parser |
|---|---|---|
| Licence | BSD-3-Clause, plus the PostgreSQL licence for the bundled Postgres source (`LICENSE.POSTGRESQL`) | Apache-2.0 |
| cgo | Required (`CGO_ENABLED=0` does not build). The server image already builds with `CGO_ENABLED=1` and gcc + musl-dev (`server-go/Dockerfile` lines 5 and 11), and a one-file program built and ran on `golang:1.24-alpine` | None |
| Binary size | +11 MB (13.1 MB against 2.2 MB for hello world); the server binary is 196 MB | +20.5 MB (22.7 MB) |
| Cold build | 9 s on 24 cores (libpg_query C code) | 22 s |
| Other | Tracks Postgres 17 syntax; last push 2026-11-25; protobuf dependency | Its `go.mod` asks for Go 1.27.3; it is TiDB's dialect, so a few valid MySQL statements may not parse (4 of 1,088 files here) |

Not measured: vitess `sqlparser` (also Apache-2.0, pure Go, a larger dependency tree). Rewrites would still be our own code either way.

## Recommendation

Keep the regex checker. On 3,266 Postgres and 2,043 MySQL real statements it matched the parse trees on every rule once the four reading
defects above were fixed, and each was a few lines in the lexer, not a reason for a parser. A parser would not have found
the table-created-in-the-same-script noise, which was the largest accuracy problem; that needs script state, which the checker now has.

Revisit a parser (pg_query_go for Postgres, as the cgo cost is small here) if the checker later has to offer a
rewrite inside a multi-action ALTER, or has to resolve names across statements beyond what text can tell. Until then
use the parsers as a test oracle: the scratch harness is `/data/claude-scratch/exc974/scratch/measure` and takes about a second to run on the corpus.
