# Functions: mutations and scheduled work

A function reaches its project's data in one of two ways:

- **The project's GraphQL or REST API**, at `EXCALIBASE_URL`, with a project
  key kept as a function secret. What you set under permissions applies to
  signed-in users and to a publishable key. A secret key skips it: it reads
  and writes everything.
- **The database itself**, at `EXCALIBASE_DB_URL`, with a driver
  for your database, such as `npm:postgres` for Postgres (allow
  `registry.npmjs.org` first, see [functions-egress.md](functions-egress.md)).
  A MySQL database gives a `mysql://` address and its certificate in
  `EXCALIBASE_DB_CA_CERT`. The platform sets the address
  at deploy; it is absent when the project has no database login yet. The
  login reads and writes every table of yours, and the API's permissions do
  not apply.

With the database itself or a secret key, check in the function who is calling
before you read or write for them.

There is no `ctx.db`: using it throws an error that says so.

A mutation is not a database transaction; open one with the driver if you need
it. What the runtime does keep per mutation is its `ctx.scheduler` calls:

- **Top-level mutation**: its `runAfter`, `runAt` and `cancel` calls are held
  until the handler returns, then sent to the platform in order. A mutation
  that throws schedules nothing.
- **Nested `ctx.runMutation`** from a mutation: its calls join the outer
  mutation's and are sent, or dropped, with them.
- **Action** (and `httpAction`): calls are sent at once and stand whatever
  the action does next. An action's `ctx.runMutation` is a new top level.

If the platform does not record a successful mutation's scheduled calls, the
caller gets `500 { "error": "the mutation succeeded but its scheduled
functions were not recorded" }` instead of a success that scheduled nothing.
Mutations run once; the runtime never retries them.
