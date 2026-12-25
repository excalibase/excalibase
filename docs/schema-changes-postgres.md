# Changing a Postgres schema without downtime

A schema change that needs a strong lock on a busy table queues behind every open
transaction that touches it, and then everything that arrives after it queues behind the
change. Excalibase protects you from the worst of it on every way it runs a change for
you: Studio's SQL editor, Studio's table, column, index, function, trigger, policy and
extension editors, Studio's row editor, the REST API behind them, and MCP (`execute_sql`
and `apply_migration`). Each run sets `lock_timeout` (5 seconds by default), retries a
statement that timed out waiting for a lock up to 3 more times, and then answers "The
table is busy", applies nothing and links this page. A script with its own transaction
control (`BEGIN`, `COMMIT`, `CALL`, `DO`) is not retried, so what it committed before the
timeout stays. An index built `CONCURRENTLY` gets no `lock_timeout` from Excalibase: it
waits for older transactions, and one cut short leaves an invalid index. A Studio editor change made of several steps (for
example a column's type and its name) runs each step on its own, so steps before the
busy one stay applied. This page is how to write the change so it needs little or no
lock to begin with.

Every statement below is checked against the PostgreSQL documentation for
[ALTER TABLE](https://www.postgresql.org/docs/current/sql-altertable.html),
[CREATE INDEX](https://www.postgresql.org/docs/current/sql-createindex.html) and
[lock_timeout](https://www.postgresql.org/docs/current/runtime-config-client.html).
Behaviour changes between major versions; read the page for your version.

## When Studio says the table is busy

Another session holds a lock your statement needs, often a transaction that was left
open. Find it and end it, or run the change later:

```sql
SELECT pid, state, xact_start, left(query, 80) AS query
FROM pg_stat_activity
WHERE datname = current_database() AND state <> 'idle'
ORDER BY xact_start;
```

If you set `lock_timeout` yourself in the SQL you run (`SET LOCAL lock_timeout = '30s'`),
Excalibase uses your value and does not retry.

## Add a column

Add it nullable, without a default that has to be computed per row:

```sql
ALTER TABLE orders ADD COLUMN shipped_at timestamptz;
```

A constant (non-volatile) `DEFAULT` is stored in the table's metadata and needs no
rewrite. A volatile default such as `clock_timestamp()`, a stored generated column or an
identity column rewrites the whole table and its indexes, so add the column without it and
fill the values in afterwards.

## Backfill in batches

Fill the new column in small committed batches so no row stays locked for long:

```sql
UPDATE orders SET shipped_at = created_at
WHERE id IN (SELECT id FROM orders WHERE shipped_at IS NULL ORDER BY id LIMIT 5000);
```

Run it again until it updates 0 rows.

## Add a constraint in two steps

Adding a `CHECK` or foreign key normally scans the table while holding a strong lock.
`NOT VALID` skips the scan; the constraint still applies to new and changed rows. Then
`VALIDATE CONSTRAINT` checks the old rows holding only a `SHARE UPDATE EXCLUSIVE` lock,
which does not block reads or writes:

```sql
ALTER TABLE orders ADD CONSTRAINT orders_shipped_after_created
  CHECK (shipped_at >= created_at) NOT VALID;
ALTER TABLE orders VALIDATE CONSTRAINT orders_shipped_after_created;

ALTER TABLE orders ADD CONSTRAINT orders_customer_fk
  FOREIGN KEY (customer_id) REFERENCES customers (id) NOT VALID;
ALTER TABLE orders VALIDATE CONSTRAINT orders_customer_fk;
```

Run the two statements as separate runs, not in one transaction: in one transaction the
strong lock from the first would be held through the long scan of the second.

For `NOT NULL`, `SET NOT NULL` scans the table unless a valid `CHECK` constraint already
proves no row is null. So add the check as `NOT VALID`, validate it, then set not null:

```sql
ALTER TABLE orders ADD CONSTRAINT orders_shipped_at_not_null CHECK (shipped_at IS NOT NULL) NOT VALID;
ALTER TABLE orders VALIDATE CONSTRAINT orders_shipped_at_not_null;
ALTER TABLE orders ALTER COLUMN shipped_at SET NOT NULL;
ALTER TABLE orders DROP CONSTRAINT orders_shipped_at_not_null;
```

## Create an index without blocking writes

A plain `CREATE INDEX` blocks inserts, updates and deletes until it finishes.
`CONCURRENTLY` builds it without locking out writes, at the cost of two table scans and a
wait for older transactions:

```sql
CREATE INDEX CONCURRENTLY orders_shipped_at_idx ON orders (shipped_at);
```

Two limits from the documentation:

- It cannot run inside a transaction block. Studio's SQL editor and MCP run each
  submission in a transaction, so run this one over a direct `psql` connection instead.
- If it fails, it leaves an `INVALID` index behind that still costs write overhead. Drop it
  and run the statement again.

## Rename a column or table: expand, then contract

`ALTER TABLE ... RENAME COLUMN` is quick, but it breaks every query that still uses the
old name the moment it commits. Roll the change out in steps instead:

1. Expand: add the new column (see above) and make the application write to both.
2. Backfill the new column from the old one in batches.
3. Move reads to the new column, and deploy.
4. Contract: once nothing reads the old column, stop writing it, then drop it.

```sql
ALTER TABLE orders DROP COLUMN old_status;
```

`DROP COLUMN` needs a brief strong lock, so do it when the table is quiet.

## Keep each step short

- Run one change per run, so a lock timeout leaves nothing half-done.
- Try the statement on a copy of your data first; table size decides how long a scan takes.
- A change that will not get its lock after the retries is not broken. Try again when
  traffic is lower.

## Advice on migrations

`apply_migration` and `POST /api/provision/{id}/migrations/` read the SQL with the same checker as the SQL editor before they run it. The saved record in the answer carries `advice` (each finding: `code`, `severity`, `message`, `statement`, `safeSql`, `followUp`) and `safeSql`, the script with the safer version of each flagged statement. Nothing is refused: the migration runs as written, and the checker only reads the text.

## Migrations that take longer than 20 seconds (EXC-1155)

`POST /api/provision/{id}/migrations/` waits up to 20 seconds for the migration. A migration that ends in that time answers `200` with its final record, as it always did. One that is still going answers `202` with the same record, `status: "RUNNING"`, its `id`, `startedAt` and a `Location` header, and goes on in the background for up to 15 minutes (the operator can change this with `MIGRATION_BACKGROUND_TIMEOUT`; the limit is the same on every plan). Send `Prefer: respond-async` to get the `202` at once.

- Read it with `GET /api/provision/{id}/migrations/{migrationId}` (the same record), or in the list from `GET .../migrations/`. It ends as `APPLIED` or `FAILED`, with `executionTimeMs` and, on a failure, the plain reason.
- Ask again with the same version and the same SQL, and you get the run that is going, not a second one. The same version with other SQL is refused with `409`. An unversioned migration can do the same with an `Idempotency-Key` header. Another migration on the same database while one runs answers `409`: they run one at a time.
- If the database's answer to `COMMIT` is lost, or the service stops while it commits, it is asked what happened: committed ends as `APPLIED`, rolled back as `FAILED` with nothing applied. If it cannot say yet, the record is `FAILED` and says the migration may or may not have been applied, the plan shows that version as `outcome unknown`, and running it answers `409`. Planning or running the version again asks the database again. It can no longer say after a restore, a failover or a copy of the project, or once the transaction is too old: then look at your schema and data, and if the change is not there, use a new version.
- A replica runs at most 8 migrations at once; the next answers `503` with `Retry-After`.
- A migration that runs past the limit is stopped, and its record says so. A versioned migration is one transaction, so a stopped one leaves nothing.
- If the service restarts while a migration runs, it is ended in the database and its record becomes `FAILED` within about two minutes. A versioned migration says it was rolled back and nothing was applied; one without a version (or an index built `CONCURRENTLY`) says it may have been partly applied, so look at the schema before running it again.
- Studio shows the migration as Running and updates the list until it ends; `apply_migration` in MCP waits until its call is 80 seconds old (a proxy cuts a silent call at about 100) and then answers the record with its id and a note.

## What the checker also flags (EXC-970)

| Statement | Why | Safe version |
|---|---|---|
| `ADD UNIQUE` / `ADD PRIMARY KEY` | builds its index under a lock that blocks writes | `CREATE UNIQUE INDEX CONCURRENTLY n ON t (cols)`, then `ALTER TABLE t ADD CONSTRAINT n UNIQUE USING INDEX n` (or `PRIMARY KEY USING INDEX n`, whose columns must already be `NOT NULL`) |
| `DROP INDEX` | queues behind running queries, and new ones queue behind it | `DROP INDEX CONCURRENTLY` (one index, no `CASCADE`) |
| `REINDEX` | blocks writes while it rebuilds | `REINDEX ... CONCURRENTLY` (Postgres 12+, not `SYSTEM`) |
| `VACUUM FULL`, `CLUSTER` | rewrite the table under a lock that blocks reads and writes | none online; run when quiet |
| `TRUNCATE`, `LOCK TABLE` without a light mode | `ACCESS EXCLUSIVE` | batched delete; name the lightest lock mode |
| `ALTER TYPE ... ADD VALUE` followed by more statements | the value cannot be used until the script commits | run it on its own first |

A safe version that uses `CONCURRENTLY` cannot run inside a transaction, so it is offered for a statement run on its own.

## Tables you create with your own login

Tables you create over a direct connection with your database login show in Studio, and Studio and the platform can read
and write their rows. They appear in the generated API only once a permission is added. Changing or dropping such a
table still takes your own login.

- This covers your login only, not tables created by other roles you add.
- A new schema you create is shared the same way. Studio can read and write its tables but cannot create tables in it,
  except in `public`.
- If you drop the `public` schema, the next change made in Studio creates it again. The tables it held are gone.
