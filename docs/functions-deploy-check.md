# Functions: the deploy check (EXC-31)

A new version of a function takes traffic only after it has loaded in the real Deno runtime. If it does not load,
the version that was running keeps serving, the caller (API, MCP, Studio) is told why, and nothing of the new
version is kept. This is the same on Kubernetes and on a single host: both call the same runtime.

## What the check does

The runtime starts the function's worker the way a normal start does: same sandbox (no environment, no write, no
subprocess, reads limited to the vendored library), same egress allowlist, same 5 second limit to finish loading.
The check runs the module's **top-level code** and waits for the worker to register its handler. **It never calls
the handler**, so a deploy cannot write data or send mail through your handler. Top-level code does run: at every
deploy, and again at every start of a worker (with `isolation = "request"`, every call). Keep it free of side
effects, and do not wait on the network there.

A version is refused, with the reason, when it does not parse, throws while loading (the message is yours:
`throw new Error("STRIPE_KEY is not set")` comes back as that), has no default handler, or does not finish loading
in 5 seconds. The last case can be a working function on a bad moment (a slow host, a package that was not
downloaded yet). The message says what was seen, that it did not finish loading in time, not why; deploy again.
Only the deploy check words it as the caller's to fix: a request whose worker does not load in time is answered
exactly as before.

## What you see

* The deploy answers **400** with the reason. The version that was running keeps answering, and `get_logs` shows
  `deploy refused: <reason>` in its logs.
* A first deploy that is refused leaves no function: nothing is stored, nothing is in the runtime, and the 400 is
  the only record.
* A runtime that is down or restarting is not the function's fault: the answer is **503** (without `Retry-After` if
  the connection broke) and never 400. The accepted version stays the stored one.

## Rules for the cases around it

* **Two deploys of one function at once, on one replica or two.** They run one at a time. Everything that writes a
  function's record or its copy in the runtime takes the function's turn first: a deploy, a delete, a secret or egress
  change that redeploys functions, a cold-start redeploy, the platform's replay, and the runtime's metadata callback.
  Callers on one replica queue in the order they asked; the head of the queue then takes a lease row in
  `function_turns` that the other replica sees. The row holds no database connection and no slot of any pool, so one
  customer's hung module delays only that customer's own function: a customer cannot use it to stall another's deploys,
  secrets or cold starts. The row carries a random owner and an expiry on the database's clock, is deleted when the turn
  ends, and is taken over once expired (expired rows nobody takes over are swept every ten minutes). A waiter polls with
  jitter; only the head of a replica's queue polls. Everything inside a turn runs under a context detached from the
  request that ends 90 seconds after the turn began; the lease lasts 150 seconds, so the work, the 30 seconds putting the
  runtime back may need, and a margin are over before another replica can take the function. Nothing renews a lease. A
  caller that waits more than two minutes gets 503 "try again". The one that asked later stays; a slow older check that
  is refused undoes nothing of a newer one, and a delete is not undone by a deploy that was already running. What is
  pushed (record, secrets, egress, shared files) is read after the turn comes, so a rotated secret is never put back
  by an older push. If the platform database cannot be reached, a deploy, delete or secret redeploy is refused with 503;
  a cold-start invoke, which needs no ordering against another replica to be safe, still loads the function under this
  replica's queue (as it did before the turn existed). While the previous release is running beside this one during an
  upgrade it does not know the lease, so nothing orders the two, as before. A single host without a platform database
  keeps the in-process queue, which is then the only writer.
* **Platform restart mid-check.** The runtime loads the new version first and the record is stored only after the
  runtime said yes. A restart between the two leaves the store on the version the caller was last told yes to; the
  runtime may serve the newer one until its own restart, and the replay then returns it to the stored one. No
  last-good copy is needed. After a deploy error that is not a plain refusal (a lost answer, a timeout) the caller is
  told no and the runtime is put back on the stored version before the turn is given up, within 30 seconds. A caller who
  closes the tab changes nothing: the deploy, the save and the schedule commit finish under the turn's context. If the
  save answers with an error, the store is read back: when it holds the new version the deploy stands, otherwise the
  runtime is made to match what the store holds.
* **Cold start after a runtime restart.** Invokes that find the function missing queue for its turn, but once one has
  loaded it the others use it instead of loading again; the same holds for the replay. A secret changed meanwhile
  is not lost: the change redeploys the functions on its own turn. The count is this replica's; if the runtime lost the
  function again right after a load, the invoke that skipped a load finds it missing once more and loads it for
  certain.
* **Secrets or environment changed between versions.** A secret change redeploys the stored version with the new
  values. If that version no longer loads with them (its top-level code reads a secret that is now missing), the
  redeploy is refused, the running copies keep the previous values, and the change is answered as saved but not
  applied (503).
* **Schedules and webhooks.** Schedules (`cron`) are written in a transaction held open across the check, so a
  refused deploy leaves the schedule as it was. HTTP routes and the function's metadata come from the stored record,
  which a refused deploy never touches; the runtime's metadata callback waits for the deploy's turn, so it lands on the
  record the deploy stored.
* **Declared tables.** A function that declares a schema has it applied before the check, as additive changes. A
  refused deploy does not remove them.
* **Versions.** Only the last accepted version is kept; there is no history to go back to beyond it.
* **Error rate after a deploy** is not watched and never rolls a version back.
