# Edge function isolation — what survives between requests

A function's worker is **reused**: it loads the module once and then answers
the function's calls, one after another and side by side. Whatever the code keeps
in a module variable, in `globalThis` or in an in-memory cache is still there for
the next call, **whoever makes it**.

> **Warning.** Do not keep one user's data in a module variable. A token, a user
> id, a claim, a response built from one user's data, or a cache that is not keyed
> by everything that decides who may see the value, is read by later calls and by
> calls that run at the same time. Keep per-call data in local variables.

```ts
let lastToken: string | null = null; // NOT reset between calls

export default async (req: Request) => {
  const previous = lastToken; // may be another caller's token: never do this
  lastToken = req.headers.get("authorization");
  return new Response("ok");
};
```

The same is true of messages: code in a function, or a package it imports, that
listens to the worker's `message` events sees the body and the sign-in claims of
every later call that worker gets.

What the runtime hands to a handler (the request, its headers and arguments,
`ctx.auth`, the scheduled calls of a mutation) belongs to that call alone.
What your own code, or a package it imports, stores outside the handler does not.

## A fresh worker per call

A function that wants every call to start from a clean module says so in its own
source:

```ts
export const isolation = "request";
```

Each call then gets a new worker, stopped when the call ends, together with any
`setTimeout` or promise still running in it. Only the exact string `"request"`
does this. `"warm"`, no export, or anything else means the worker is reused. The
setting is read from the module's exports at deploy, so `export * from "dep"` can
bring it in from a dependency.

## When a reused worker is replaced

Module state can be gone at any call. The runtime starts a new worker:

| When | Calls on the old worker |
|---|---|
| a new version is deployed | those running finish on the old version, with the calls they make to their own function (see below); others still waiting run on the new one |
| it has answered `EXCALIBASE_WORKER_MAX_CALLS` calls (10000) | finish |
| after a call, its heap and buffers are over `EXCALIBASE_WORKER_MEMORY_MARK_BYTES` (20 MiB, or an eighth of the container's spare memory if that is more), and over what the worker held before its first call plus 4 MiB | finish |
| a call reaches the 30 s limit and the worker still answers a ping | the others finish |
| it does not answer the ping in 2 s, or never began a call within the limit | calls it had begun fail; calls it had not begun get `503` with `Retry-After` |
| it crashes (an uncaught error) | calls it had begun fail; calls it had not begun get `503` with `Retry-After` |
| no call for `EXCALIBASE_WARM_IDLE_TTL_MS` (ten minutes; `0` turns this off) | none are running |
| a call waits for a place and this worker has no call, or first answered half a second ago (2 s after its start if it has not answered) | finish |

A function that is deleted stops its workers and its running calls fail.

A function that does quiet background work (a `setInterval` that fetches, an open
outgoing WebSocket) looks idle. A line in the function's logs says when its idle
worker was stopped. To turn the idle limit off for one function:

```js
export const idleEviction = false;
```

It does not protect against the other rows of the table. If a new worker fails to
start, the failure is logged and calls get it for 3 seconds before another start
is tried.

## Limits

How many workers live at once, reused or per call, follows the runtime
container's memory limit (each is budgeted 24 MiB), at least one;
`EXCALIBASE_MAX_REQUEST_WORKERS` overrides it. One function never takes the last
place while others exist. A call that needs a worker waits up to 10 s for one,
and at most `EXCALIBASE_MAX_QUEUED_REQUESTS` (default 4 per place) wait; past
either the runtime answers `503` with `Retry-After: 1`. One reused worker holds
up to `EXCALIBASE_WORKER_MAX_IN_FLIGHT` calls (64); four times as many wait, for
up to 10 s, then the same `503`. Calls a function makes with `ctx.run*` are
counted apart for each nesting depth, with the same numbers, so they never wait
for a turn their caller holds. A reused function that calls itself is answered by
the worker that made the call, so by the same version even after a deploy. With
`isolation = "request"` such a call is like any other: it needs a place of its
own and runs the version that is live when it gets one.

### More busy functions than places

They take turns. While a call waits for a place, a worker that first answered
half a second ago (or has no call, or has not answered within 2 s) takes no new calls, finishes the ones it has and
stops; that function's next calls wait for a place in the same line. So the
module state of such functions is lost often, and a long call keeps the place,
and the new calls of its function, waiting until it ends; a call that waits more
than 10 s gets `503`. A worker waiting for a `ctx.run*` call it made is asked to
leave only after the others. More memory gives the runtime more places.

### Chains of calls

Each function in a chain (`a` calls `b` calls `c`) holds a place while it waits
for the next, and calls made in parallel each need their turn. So a long or wide
chain can be refused when all places are taken: after 10 s it answers `503` with
`Retry-After: 1`, unless a handler catches the error and answers something else.
The functions earlier in the chain have already run up to that call, so make sure
that trying again is safe.

Functions that call each other in a circle end the same way, and the answer says
to look for one. In a gVisor sandbox, which takes memory of its own at start, a
runtime had 3 places at 192 MiB (the Free size), 5 at 256 MiB (Standard) and 16
at 512 MiB (Enterprise); the runtime logs its number when it starts.

A function whose calls take it over the memory mark, by what they allocate or by
what they load on first use and keep, gets a new worker every one or few calls:
slower, but not an error. Data loaded at the top of the module is counted before
the first call and does not have this effect.

The memory mark is looked at **between** calls. Calls that run side by side add
up their memory, and a single call, or many at once, that allocates a lot can
still pass the container's limit and restart the runtime.

## Cost

Calls per second with 4 callers, in a container limited to 128 MiB on a developer
PC (not a server; your numbers will differ):

| Function | Reused worker | `isolation = "request"` |
|---|---|---|
| tiny handler | 2500 | 34 |
| handler that imports zod | 1400 | 27 |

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
floating promise) may be cut short: the worker can be replaced at any time. Await
what you need before you return.
