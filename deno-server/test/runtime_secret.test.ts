// EXC-965: the runtime takes its secret from a file, and user code can reach neither the file nor the
// environment it never had. Answers "can a function read RUNTIME_SECRET?" under the permissions the
// image really grants: the worker has env: false and a read grant for the vendored lib alone.

import { assertEquals, assertStringIncludes } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { startRuntime } from "./harness.ts";

const PROBE = `import process from "node:process";
export default async () => {
  const out = {};
  for (const path of ["RUNTIME_SECRET_FILE_PATH", "/proc/self/environ", "/proc/1/environ", "/run/secrets/runtime-secret"]) {
    try { out[path] = "READ " + (await Deno.readTextFile(path)).slice(0, 40); } catch (_) { out[path] = "refused"; }
  }
  // A worker's import of a file: URL is checked against the main thread's grants, not its own.
  for (const spec of [{ with: undefined }, { with: { type: "text" } }]) {
    const key = "import" + (spec.with ? " as text" : "");
    try {
      const imported = spec.with ? await import("file://RUNTIME_SECRET_FILE_PATH", spec) : await import("file://RUNTIME_SECRET_FILE_PATH");
      out[key] = "READ " + String(imported.default).slice(0, 40);
    } catch (err) {
      const message = String(err.message);
      out[key] = (message + String(err.stack)).includes("test-runtime-secret") ? "LEAKED in the error" : /Requires read access|NotCapable|PermissionDenied|is not a valid module type/.test(message) ? "refused" : "UNEXPECTED " + message.slice(0, 80);
    }
  }
  try { out.denoEnv = String(Deno.env.get("RUNTIME_SECRET")) + "|" + String(Deno.env.get("RUNTIME_SECRET_FILE")); } catch (_) { out.denoEnv = "refused"; }
  try { out.processEnv = String(process.env.RUNTIME_SECRET) + "|" + String(process.env.RUNTIME_SECRET_FILE); } catch (_) { out.processEnv = "refused"; }
  return Response.json(out);
};`;

Deno.test({
  name: "exc-965: the runtime starts from a secret file and answers only with that secret",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true, secretFile: true, imageEnvPermissions: true });
    try {
      assertEquals((await rt.deploy("p__ok", `export default async () => Response.json({ ok: true });`)).status, 201);
      const wrong = await rt.raw("/deploy", { method: "POST", headers: { "X-Runtime-Secret": "nope", "Content-Type": "application/json" }, body: "{}" });
      assertEquals(wrong.status, 403);
      await wrong.body?.cancel();
    } finally {
      await rt.stop();
    }
  },
  sanitizeOps: false,
  sanitizeResources: false,
});

Deno.test({
  name: "exc-965: function code reads neither the secret file, the process environment nor RUNTIME_SECRET",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true, secretFile: true, imageEnvPermissions: true });
    try {
      await rt.deploy("p__probe", PROBE.replaceAll("RUNTIME_SECRET_FILE_PATH", rt.secretFilePath ?? "missing"));
      const res = await rt.invoke("p__probe", {});
      assertEquals(res.status, 200, res.body);
      const seen = JSON.parse(res.body) as Record<string, string>;
      for (const [what, got] of Object.entries(seen)) {
        if (what === "denoEnv" || what === "processEnv") assertEquals(got === "undefined|undefined" || got === "refused", true, `${what}: ${got}`);
        else assertEquals(got, "refused", what);
      }
      assertEquals(res.body.includes("test-runtime-secret"), false);
    } finally {
      await rt.stop();
    }
  },
  sanitizeOps: false,
  sanitizeResources: false,
});

Deno.test("exc-965: without a file or the operator's say-so, the runtime does not start", async () => {
  const child = new Deno.Command(Deno.execPath(), {
    args: ["run", "--allow-env", "--allow-read", "--allow-net", "--unstable-worker-options", new URL("../server.ts", import.meta.url).pathname],
    env: { RUNTIME_SECRET: "x", PORT: "0", EXCALIBASE_MEMORY_LIMIT_BYTES: "536870912" },
    stdout: "piped", stderr: "piped",
  });
  const out = await child.output();
  assertEquals(out.code, 1);
  assertStringIncludes(new TextDecoder().decode(out.stderr), "RUNTIME_SECRET_FILE is required");
});
