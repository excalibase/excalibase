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

At most `EXCALIBASE_MAX_REQUEST_WORKERS` fresh workers run at once per runtime
(default 32). Further requests wait for a free one for up to 10 s, then fail
with a "runtime busy" error.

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

Any other value (a missing export, `"request"`, `"Warm"`, a typo) means a fresh
worker per request. The setting is read at deploy time from the function's own
source, so it shows up in code review.
