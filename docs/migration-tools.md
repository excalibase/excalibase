# Prisma and Drizzle

Studio's Connect tab shows a **Prisma and Drizzle** card once a Postgres database's public port
is open: the `.env` lines, `prisma.config.ts`, `drizzle.config.ts` and, where TLS is required, the
certificate authority to save beside your project files. The API (`GET
/api/projects/{id}/db-endpoint`, field `migrationTools`) and the MCP tool `get_db_endpoint` send the
same text.

Put your database password in place of `<password>`. A generated password goes in as it is. In one
you chose, write every character that is not a letter or a digit as its percent code: `%` is `%25`,
`/` is `%2F`, `#` is `%23`, `?` is `%3F`, `@` is `%40`, `:` is `%3A`, a space is `%20`. The other
addresses on the Connect tab take the password the same way.

## The second database

`prisma migrate dev` replays your migrations in an empty "shadow" database. Your login may not
create databases, so every Postgres project has one ready: your database's name with `_shadow`
on the end (`app_shadow`). Your login can connect to it, and so can the app login
(`excalibase_runtime`).

**Prisma empties it whenever it runs. Keep nothing there.** It holds the `vector` and `postgis`
extensions when your database does. If you close it to connections, it is opened again. If you drop it, it is made again within ten minutes. A project
made before this existed gets it within ten minutes of the platform's update, a paused one within
ten minutes of its resume. Until then `migrate dev` answers P1003 (database does not exist).

## A table made in Studio

A table made in Studio is in no migration file. `prisma migrate dev` then asks to reset your
database ("All data will be lost") and `prisma migrate deploy` stops with P3005. **Answer no**, and
take the table into your migrations first.

**Commit `prisma/schema.prisma` before you start:** `prisma db pull` removes the models you have not
migrated yet. Put them back from that commit afterwards. The lines are for bash or zsh.

```bash
npx prisma db pull
name=$(date -u +%Y%m%d%H%M%S)_from_database
mkdir -p prisma/migrations
if [ -f prisma/migrations/migration_lock.toml ]; then from=--from-migrations=prisma/migrations; else from=--from-empty; fi
npx prisma migrate diff "$from" --to-schema prisma/schema.prisma --script > from_database.sql
mkdir prisma/migrations/$name && mv from_database.sql prisma/migrations/$name/migration.sql
printf 'provider = "postgresql"\n' > prisma/migrations/migration_lock.toml
npx prisma migrate resolve --applied $name
```

Studio's table stays Studio's to alter: a migration that changes it stops with "must be owner".
`drizzle-kit push` asks before it drops a table that is not in your schema.
