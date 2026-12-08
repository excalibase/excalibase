# Edge function isolation — what survives between requests

Each invocation of an edge function runs in its **own fresh worker**. Whatever
a request leaves in a module variable, in `globalThis` or in an in-memory cache
is gone when the request ends. The next request, from the same end user or any
other, starts from a clean module, and two requests that overlap never share
state.

```ts
let lastToken: string | null = null; // reset for every request

export default async (req: Request) => {
  const previous = lastToken;
  lastToken = req.headers.get("authorization");
  return Response.json({ previous }); // always { previous: null }
};
```

This is the default and needs no setting. Module top-level code runs on every
request, so keep it cheap.

## Cost

A fresh worker has to boot before it can answer. Measured locally (Deno 2.7.14,
whole `/invoke` round trip, median of 40, p95 41 to 63 ms):

| Function | Warm worker | Fresh worker per request |
|---|---|---|
| tiny handler | 0.7 ms | 31 ms |
| 200 KB bundle | 0.8 ms | 43 ms |
| v2 handler with `@excalibase/server` and zod | 0.7 ms | 35 ms |

How many fresh workers run at once follows the runtime container's memory
limit (each is budgeted 24 MB, measured about 22 MB for a 200 KB bundle), at
least one, so a 128Mi Free pod runs only a few at a time. Set
`EXCALIBASE_MAX_REQUEST_WORKERS` to override it. One function never takes the
last free slot while others exist. Further requests wait up to 10 s for a slot,
and at most `EXCALIBASE_MAX_QUEUED_REQUESTS` (default 4 per slot) may wait; past
either the runtime answers `503` with `Retry-After: 1`. A bigger bundle costs
more memory per worker.

A warm function's worker does not stay forever. After `EXCALIBASE_WARM_IDLE_TTL_MS`
(default 600000, ten minutes) with no request running and nothing heard from the
worker (a log line or a call it makes counts), the runtime stops it, writes a line
to the function's logs, and boots a new one on the next request, which starts with
empty module state like a fresh deploy. A busy worker is never stopped. `0` turns
eviction off for the whole runtime; a value that is not zero or a positive number
stops the runtime from starting.

A warm function that does quiet background work (a `setInterval` that fetches, an
open outgoing WebSocket) looks idle and is stopped. To keep it running, declare it
the way you declare `isolation`, with exactly this export:

```js
export const isolation = "warm";
export const idleEviction = false;
```

Any other value is ignored. If the new worker fails to start, the failure is
logged and requests get it for 3 seconds before another start is tried; deploying
again clears the wait.

The Cache API (`caches`) and nested workers (`Worker`) are not available in
functions. Deleting a global is not a sandbox boundary, though: a worker made
some other way starts with fresh globals. What actually turns the cache off is
the filesystem. Deno keeps the cache's data under `TMPDIR` (older versions) or
under `$DENO_DIR/location_data` (2.9), so the image points `TMPDIR` at a path
nothing can write (`/nonexistent`) and makes `/deno-dir/location_data` root-owned
and read-only; the pod sets the same `TMPDIR`. The cache then cannot open from any
worker. Without that it would be shared by every request, function and project
on the runtime, and survive restarts. CI runs the Deno version the image ships
and checks, inside the built image, that a nested worker's `caches.open().put()`
fails.

`deno.json` also refuses `node:worker_threads`, `node:cluster` and `node:module`
(and their bare names), `process.getBuiltinModule` refuses the same modules and
`node:child_process`, and the `Worker`, `BroadcastChannel` and `navigator.locks`
globals are removed (the last two are shared by every worker in the runtime
process, so they would carry messages and lock names between requests).
`node:process` and `process` map to a small shim that re-exports the guarded
process object, so a named import such as `getBuiltinModule` is guarded too.
Code that imports an npm package's own `node:process` is not affected by the map. This is defence in depth: it makes starting
extra threads hard, and the cap on workers is the real limit.

**Known limit.** An npm package that starts threads itself (for example
`npm:piscina`) is not stopped by any of this, and it can get round the worker
cap. The pod's memory limit is the backstop: a runaway function takes down its
own project's runtime pod, not other projects', because each project has its own
runtime pod. Only a shared runtime (the docker provisioner mode, or
`deno-server/k8s/deployment-shared.yaml`) puts several projects in one process,
and there that route is cross-tenant. Do not run untrusted projects on a shared
runtime.

The runtime needs to know its memory limit: `EXCALIBASE_MEMORY_LIMIT_BYTES` is
required and the runtime refuses to start without it. The Kubernetes pod passes
it from the container's own limit; when you run the image yourself, pass the
limit you give the container.

Work started but not finished when the response is sent (a `setTimeout`, a
floating promise) is stopped with the worker. Await what you need before you
return.

## Opting in to a warm worker

If the boot cost matters and the function keeps nothing that belongs to a
single caller, it can ask to stay warm. Export the exact string `"warm"`:

```ts
export const isolation = "warm";

const rates = new Map<string, number>(); // shared by EVERY caller of this function

export default async (req: Request) => { /* ... */ };
```

> **Warning.** A warm worker is shared by every end user of the function, and by
> requests that overlap. A module variable, `globalThis` property or cache
> written while serving one end user is visible to the next end user. Never
> keep a token, a user id, a claim, a response built from one user's data or a
> cache keyed by anything other than the full request identity in module scope
> of a warm function. Keep per-request data in local variables.

The setting is read from the module's exports, so `export * from "dep"` where
`dep` exports `isolation = "warm"` turns warm mode on too. Check what a
dependency re-exports.

Any other value (a missing export, `"request"`, `"Warm"`, a typo) means a fresh
worker per request. The setting is read at deploy time from the function's own
source, so it shows up in code review.
