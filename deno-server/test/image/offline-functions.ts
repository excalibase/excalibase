// Run inside the built image with no network: a project's runtime has none
// unless its allowlist says so, so every module a v2 function is documented
// to import (the vendored lib, zod through the import map or by npm spec)
// must load from the image's own cache.
const functions: Record<string, string> = {
  bareZod: `import { mutation } from "npm:@excalibase/server@0.11.0";
import { z } from "zod";
var __excalibase_default = mutation({ args: z.object({ n: z.number() }), handler: async (_c, a) => ({ n: a.n }) });
export default __excalibase_default;`,
  npmZod: `import { mutation } from "npm:@excalibase/server@0.11.0";
import { z } from "npm:zod@^3.22.0";
var __excalibase_default = mutation({ args: z.object({ n: z.number() }), handler: async (_c, a) => ({ n: a.n }) });
export default __excalibase_default;`,
};
const headers = { "Content-Type": "application/json", "X-Runtime-Secret": Deno.env.get("RUNTIME_SECRET") ?? "" };
let failed = false;
for (const [id, code] of Object.entries(functions)) {
  const deploy = await fetch("http://localhost:8000/deploy", { method: "POST", headers, body: JSON.stringify({ id, code, secrets: {} }) });
  const invoke = await fetch(`http://localhost:8000/invoke/${id}`, {
    method: "POST", headers,
    body: JSON.stringify({ method: "POST", url: `/invoke/${id}`, headers: {}, body: JSON.stringify({ args: { n: 3 } }) }),
  });
  const answer = await invoke.json();
  const ok = deploy.status === 201 && answer.status === 200 && JSON.parse(answer.body).data?.n === 3;
  console.log(`${ok ? "ok" : "FAIL"} ${id}: deploy ${deploy.status}, invoke ${JSON.stringify(answer).slice(0, 200)}`);
  failed ||= !ok;
}
if (failed) Deno.exit(1);

// EXC-336: what a function must not reach, checked in the built image: the
// globals and built-ins that would carry data between requests and projects or
// start threads past the per-request worker cap.
const sealed = `export default async () => {
  const out = { broadcast: typeof BroadcastChannel, worker: typeof Worker, caches: typeof caches, locks: typeof navigator.locks };
  for (const spec of ["node:worker_threads", "worker_threads", "node:cluster"]) {
    try { process.getBuiltinModule(spec); out[spec] = "LOADED"; } catch (_) { out[spec] = "refused"; }
    try { await import(spec); out["import " + spec] = "LOADED"; } catch (_) { out["import " + spec] = "refused"; }
  }
  try {
    const named = await import("node:process");
    named.getBuiltinModule("node:worker_threads");
    out["named node:process"] = "LOADED";
  } catch (_) { out["named node:process"] = "refused"; }
  return Response.json(out);
};`;
const wantSealed = {
  broadcast: "undefined", worker: "undefined", caches: "undefined", locks: "undefined",
  "named node:process": "refused",
  "node:worker_threads": "refused", "import node:worker_threads": "refused",
  worker_threads: "refused", "import worker_threads": "refused",
  "node:cluster": "refused", "import node:cluster": "refused",
};
await fetch("http://localhost:8000/deploy", { method: "POST", headers, body: JSON.stringify({ id: "p__sealed", code: sealed, secrets: {} }) }).then((r) => r.body?.cancel());
const sealedRes = await (await fetch("http://localhost:8000/invoke/p__sealed", {
  method: "POST", headers, body: JSON.stringify({ method: "POST", url: "/invoke/p__sealed", headers: {}, body: "{}" }),
})).json();
const seen = JSON.parse(sealedRes.body) as Record<string, string>;
const wrongKeys = Object.keys(wantSealed).filter((key) => seen[key] !== wantSealed[key as keyof typeof wantSealed]);
const sealedOk = wrongKeys.length === 0 && Object.keys(seen).length === Object.keys(wantSealed).length;
console.log(`${sealedOk ? "ok" : "FAIL"} sealed globals, mismatches: ${wrongKeys.join(",") || "none"}`);
// location_data must be owned by root and not writable by the deno user.
const info = Deno.statSync("/deno-dir/location_data");
const modeOk = ((info.mode ?? 0) & 0o777) === 0o555 && info.uid === 0;
console.log(`${modeOk ? "ok" : "FAIL"} /deno-dir/location_data uid=${info.uid} mode=${((info.mode ?? 0) & 0o777).toString(8)}`);
if (!sealedOk || !modeOk) Deno.exit(1);
