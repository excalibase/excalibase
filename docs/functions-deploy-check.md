# Functions: the deploy check (EXC-31)

A new version of a function takes traffic only after it has loaded in the real Deno runtime. If it does not load,
the version that was running keeps serving, the caller (API, MCP, Studio) is told why, and nothing of the new
version is kept. This is the same on Kubernetes and on a single host: both call the same runtime.

## What the check does

The runtime starts the function's worker the way a normal start does: same sandbox (no environment, no write, no
subprocess, reads limited to the vendored library), same egress allowlist, same 5 second limit to finish loading.
The check runs the module's **top-level code** and waits for the worker to register its handler. **It never calls
the handler**, so a deploy cannot write data or send mail through your handler. Top-level code does run: at every
deploy, and again at every start of a worker (with the default per-request isolation, every request). Keep it free of side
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
* A runtime that is down or restarting is not the function's fault: the answer is **503** (**502** if the
  connection broke) and never 400. The accepted version stays the stored one.

## Rules for the cases around it

* **Two deploys of one function at once, on one replica or two.** They run one at a time. Everything that writes a
  function's record or its copy in the runtime takes the function's turn first: a deploy, a delete, a secret or egress
  change that redeploys functions, a cold-start redeploy, the platform's replay, and the runtime's metadata callback.
  Callers on one replica queue in the order they asked; the head of the queue then takes a Postgres advisory lock
  that the other replica sees (two replicas run side by side in a rolling upgrade). A waiter holds no database
  connection: it polls, and only the head of a queue polls. The database frees the lock if its holder's connection
  dies, so a crashed replica cannot keep a function locked. The one that asked later stays; a slow older check that is
  refused undoes nothing of a newer one, and a delete is not undone by a deploy that was already running. What is
  pushed (record, secrets, egress, shared files) is read after the turn comes, so a rotated secret is never put back
  by an older push. A caller that waits more than two minutes for another replica's deploy gets 503 "try again".
  A single host without a platform database keeps the in-process queue, which is then the only writer.
* **Platform restart mid-check.** The runtime loads the new version first and the record is stored only after the
  runtime said yes. A restart between the two leaves the store on the version the caller was last told yes to; the
  runtime may serve the newer one until its own restart, and the replay then returns it to the stored one. No
  last-good copy is needed. After any deploy error that is not a plain refusal (a lost answer, a timeout, the caller
  gone), and if the record cannot be stored after the yes, the caller is told no and the runtime is put back on the
  stored version before the turn is given up, within 30 seconds.
* **Cold start after a runtime restart.** Invokes that find the function missing queue for its turn, but once one has
  loaded it the others use it instead of loading again; the same holds for the replay. A secret changed meanwhile
  is not lost: the change redeploys the functions on its own turn.
* **Secrets or environment changed between versions.** A secret change redeploys the stored version with the new
  values. If that version no longer loads with them (its top-level code reads a secret that is now missing), the
  redeploy is refused, the running copies keep the previous values, and the change is answered as saved but not
  applied (502).
* **Schedules and webhooks.** Schedules (`cron`) are written in a transaction held open across the check, so a
  refused deploy leaves the schedule as it was. HTTP routes and the function's metadata come from the stored record,
  which a refused deploy never touches; the runtime's metadata callback waits for the deploy's turn, so it lands on the
  record the deploy stored.
* **Declared tables.** A function that declares a schema has it applied before the check, as additive changes. A
  refused deploy does not remove them.
* **Versions.** Only the last accepted version is kept; there is no history to go back to beyond it.
* **Error rate after a deploy** is not watched and never rolls a version back.
