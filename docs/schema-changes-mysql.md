# Changing a MySQL schema without downtime

On MySQL, a schema change waits for a metadata lock on the table. A transaction that read
the table and was never committed holds one, and the change then blocks every statement
that arrives after it. Excalibase protects you from the worst of it on every way it runs
SQL for you: Studio's SQL editor, Studio's table, column, index and row editors, the REST
API behind them, and MCP's `execute_sql`. Each run sets `lock_wait_timeout` (metadata locks,
which DDL waits for) and `innodb_lock_wait_timeout` (row locks, which `UPDATE`, `DELETE`
and `INSERT` wait for) to 5 seconds by default, retries a single statement that timed out
up to 3 more times, and then answers "The table is busy" and links this page. The
settings live on a connection that is thrown away after the run, so they never reach
your application's sessions. This page is how to write the change so it needs little or
no lock to begin with.

Every statement below is checked against the MySQL 8.4 reference manual:
[Online DDL operations](https://dev.mysql.com/doc/refman/8.4/en/innodb-online-ddl-operations.html),
[Online DDL performance and concurrency](https://dev.mysql.com/doc/refman/8.4/en/innodb-online-ddl-performance.html)
and [ALTER TABLE](https://dev.mysql.com/doc/refman/8.4/en/alter-table.html).

## What to know first

- MySQL commits each DDL statement as it runs, so a script that fails part way keeps
  what ran before. Studio retries only a script of one statement; run each change on its
  own.
- If you set `lock_wait_timeout` or `innodb_lock_wait_timeout` yourself in the SQL you
  run, Excalibase sets neither, so the other keeps the server's default, and does not
  retry.

## Ask for the online way, and fail if it is not possible

`ALTER TABLE` takes an `ALGORITHM` and a `LOCK` clause. Naming them turns "silently
copies the whole table and blocks writes" into an error you see before anything happens:

- `ALGORITHM=INSTANT` only changes metadata. It is the default in MySQL 8.4 for the
  statements that support it.
- `ALGORITHM=INPLACE` avoids copying the table; concurrent changes are normally
  allowed.
- `LOCK=NONE` permits concurrent reads and writes, and the statement fails with an error
  if it cannot.

Naming an algorithm the statement does not support fails with an error instead of
falling back. `LOCK=NONE` cannot be combined with `ALGORITHM=INSTANT`: only
`LOCK=DEFAULT` is permitted for `INSTANT`.

## Add a column

```sql
ALTER TABLE orders ADD COLUMN shipped_at datetime NULL, ALGORITHM=INSTANT;
```

An instant add cannot be combined with other `ALTER TABLE` actions that do not support
`INSTANT`, and does not work on `ROW_FORMAT=COMPRESSED` tables or tables with a `FULLTEXT`
index. If it is refused, `ALGORITHM=INPLACE, LOCK=NONE` rebuilds the table in place while
writes continue. Adding an auto-increment column does not allow concurrent writes.

## Backfill in batches

```sql
UPDATE orders SET shipped_at = created_at WHERE shipped_at IS NULL LIMIT 5000;
```

Run it again until it changes 0 rows.

## Add an index

```sql
ALTER TABLE orders ADD INDEX orders_shipped_at_idx (shipped_at), ALGORITHM=INPLACE, LOCK=NONE;
```

The table stays available for reads and writes while the index builds.

## Rename a column: expand, then contract

Renaming a column keeps writes flowing when you keep the same data type and nullability
and change only the name:

```sql
ALTER TABLE orders CHANGE old_status status varchar(20) NOT NULL, ALGORITHM=INPLACE, LOCK=NONE;
```

(Write the column's full current definition after the new name; only the name may
differ.) The rename still breaks every query that uses the old name the moment it commits,
so for a live application roll it out in steps:

1. Expand: add the new column and make the application write to both.
2. Backfill it from the old column in batches.
3. Move reads to the new column.
4. Contract: stop writing the old column, then drop it:

```sql
ALTER TABLE orders DROP COLUMN old_status, ALGORITHM=INSTANT;
```

Dropping with an algorithm other than `INSTANT` reorganises the data and is expensive.

## When Studio says the table is busy

A transaction that read the table and has not committed or rolled back holds a shared
metadata lock, and your change waits for it to finish. Meanwhile it also blocks every
statement that arrives after it. Look for the waiting statements:

```sql
SHOW FULL PROCESSLIST;
```

A waiting statement shows `Waiting for table metadata lock`. Commit or end the long-lived
or idle transaction that holds the lock in your application, then run the change again.

An `UPDATE` or `DELETE` that says the table is busy waited for a row another transaction
has locked. The `sys` schema lists who waits for whom:

```sql
SELECT waiting_query, blocking_pid, blocking_query, wait_age
FROM sys.innodb_lock_waits;
```

End the blocking transaction in your application, or run the change again when it is done.

## What the checker also flags (EXC-971)

Checked against the MySQL 8.4 manual, "Online DDL Operations".

| Statement | What MySQL does | Safe version |
|---|---|---|
| `MODIFY` / `CHANGE c c ...` | a data type change is `ALGORITHM=COPY` only and blocks writes; only a longer `VARCHAR` in the same length-byte class is in place | name `ALGORITHM=INPLACE, LOCK=NONE` so MySQL refuses a copy; to change a type online, add a column, copy in batches, switch, drop |
| `ADD PRIMARY KEY` | in place, writes continue, but a heavy rebuild | `ALGORITHM=INPLACE, LOCK=NONE` |
| `DROP PRIMARY KEY` alone | a copy that blocks writes | none; `DROP PRIMARY KEY, ADD PRIMARY KEY (...)` in one ALTER is in place |
| `CONVERT TO CHARACTER SET` | rebuilds when the encoding differs; writes are blocked | none online |
| `OPTIMIZE TABLE` | in place rebuild, writes continue; `ALGORITHM` and `LOCK` are not allowed on it | none; run it when quiet |
| `ADD FOREIGN KEY` with `foreign_key_checks` on | a copy; in place only with the checks off, which skips checking existing rows | check for orphaned rows, then `SET foreign_key_checks=0` around an `ALGORITHM=INPLACE, LOCK=NONE` ALTER |
