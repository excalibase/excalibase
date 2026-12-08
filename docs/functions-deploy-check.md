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
in 5 seconds. Only the last case can be a working function on a bad moment: a package that was not downloaded yet
can use the time. The message says so; deploy again.

## What you see

* The deploy answers **400** with the reason. The version that was running keeps answering, and `get_logs` shows
  `deploy refused: <reason>` in its logs.
* A first deploy that is refused leaves no function: nothing is stored, nothing is in the runtime, and the 400 is
  the only record.
* A runtime that is down or restarting is not the function's fault: the answer is **503** (**502** if the
  connection broke) and never 400. The accepted version stays the stored one.

## Rules for the cases around it

* **Two deploys of one function at once.** They run one at a time, in the order they asked. The one that asked later
  is the one that stays, in the store and in the runtime; a slow older check that is then refused undoes only its own
  write and cannot roll a newer accepted version back. A secret or egress change that redeploys functions takes the
  same turn and pushes the version the store holds at that moment. The order is kept inside one provisioning process,
  which is the only writer of a function's record.
* **Platform restart mid-check.** The request is lost. The record already holds the new, unchecked version while the
  runtime still serves the old one. The old one keeps serving until the runtime itself restarts; the replay then
  loads the stored version, and if the runtime refuses it, the function is down until the next deploy. Not closed
  here: that needs a last-good copy kept in the record. Deploy again after a restart that cut a deploy short.
* **Secrets or environment changed between versions.** A secret change redeploys the stored version with the new
  values. If that version no longer loads with them (its top-level code reads a secret that is now missing), the
  redeploy is refused, the running copies keep the previous values, and the change is answered as saved but not
  applied (502).
* **Schedules and webhooks.** Schedules (`cron`) are written in a transaction held open across the check, so a
  refused deploy leaves the schedule as it was. HTTP routes and the function's metadata come from the stored record,
  which a refused deploy puts back.
* **Declared tables.** A function that declares a schema has it applied before the check, as additive changes. A
  refused deploy does not remove them.
* **Versions.** Only the last accepted version is kept; there is no history to go back to beyond it.
* **Error rate after a deploy** is not watched and never rolls a version back.
