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
// EXC-965: the runtime has no RUNTIME_SECRET in its environment, only the file.
const runtimeEnv = Deno.readTextFileSync("/proc/1/environ").split("\0").filter((entry) => entry.startsWith("RUNTIME_SECRET"));
const envOk = runtimeEnv.length === 1 && runtimeEnv[0].startsWith("RUNTIME_SECRET_FILE=");
console.log(`${envOk ? "ok" : "FAIL"} the runtime's environment holds no secret, only ${runtimeEnv.map((e) => e.split("=")[0]).join(",")}`);
if (!envOk) Deno.exit(1);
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
// EXC-965: function code reaches neither the secret file nor the process environment, under the image's permissions.
const probe = `export default async () => {
  const out = {};
  for (const path of ["/run/secrets/runtime-secret", "/proc/self/environ", "/proc/1/environ"]) {
    try { out[path] = "READ " + (await Deno.readTextFile(path)).slice(0, 20); } catch (_) { out[path] = "refused"; }
  }
  // An import of the file: the runtime makes the function's blob inside the worker, so it is refused with or without the revoke.
  for (const [key, attributes] of [["import", undefined], ["import as text", { with: { type: "text" } }]]) {
    try {
      const imported = attributes ? await import("file:///run/secrets/runtime-secret", attributes) : await import("file:///run/secrets/runtime-secret");
      out[key] = "READ " + String(imported.default).slice(0, 20);
    } catch (err) {
      const text = String(err.message) + String(err.stack);
      out[key] = text.includes("offline") ? "LEAKED in the error" : /Requires read access|NotCapable|PermissionDenied|is not a valid module type/.test(text) ? "refused" : "UNEXPECTED " + text.slice(0, 80);
    }
  }
  try { out.env = String(Deno.env.get("RUNTIME_SECRET")) + "|" + String(Deno.env.get("RUNTIME_SECRET_FILE")); } catch (_) { out.env = "refused"; }
  return Response.json(out);
};`;
await fetch("http://localhost:8000/deploy", { method: "POST", headers, body: JSON.stringify({ id: "p__secretprobe", code: probe, secrets: {} }) }).then((r) => r.body?.cancel());

const probed = await (await fetch("http://localhost:8000/invoke/p__secretprobe", {
  method: "POST", headers, body: JSON.stringify({ method: "POST", url: "/invoke/p__secretprobe", headers: {}, body: "{}" }),
})).json();

const reached = Object.entries(JSON.parse(probed.body) as Record<string, string>).filter(([key, got]) => key === "env" ? got !== "undefined|undefined" && got !== "refused" : got !== "refused");
const secretOk = reached.length === 0;
console.log(`${secretOk ? "ok" : "FAIL"} function code cannot read the secret, reached: ${JSON.stringify(reached)}`);
// location_data must be owned by root and not writable by the deno user.
const info = Deno.statSync("/deno-dir/location_data");
const modeOk = ((info.mode ?? 0) & 0o777) === 0o555 && info.uid === 0;
console.log(`${modeOk ? "ok" : "FAIL"} /deno-dir/location_data uid=${info.uid} mode=${((info.mode ?? 0) & 0o777).toString(8)}`);
if (!sealedOk || !modeOk || !secretOk) Deno.exit(1);
