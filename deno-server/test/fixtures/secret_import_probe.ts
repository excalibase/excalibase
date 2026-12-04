// Run by secret_import.test.ts: the user module's blob is made on the main thread here (the runtime makes it in the worker), and a main thread that may read the secret file loads it the way server.ts
// does, then boots a worker with a scoped read grant (as worker_boot.ts does) that tries to import it.
import { loadAndSealRuntimeSecret } from "../../runtime/runtime_secret.ts";

const secret = loadAndSealRuntimeSecret(Deno.env, (path) => Deno.readTextFileSync(path), (path) => Deno.permissions.revokeSync({ name: "read", path }));
const file = Deno.env.get("RUNTIME_SECRET_FILE")!;
const attempts: Record<string, string> = {
  staticImport: `import "file://${file}"; export default "loaded";`,
  dynamicImport: `export default await import("file://${file}").then(() => "loaded");`,
  staticText: `import text from "file://${file}" with { type: "text" }; export default text;`,
};

function attempt(code: string): Promise<string> {
  const user = URL.createObjectURL(new Blob([code], { type: "application/typescript" }));
  const boot = `try { const m = await import(${JSON.stringify(user)}); self.postMessage("GOT " + String(m.default)); } catch (e) { self.postMessage("ERR " + (e?.message ?? e)); }`;
  const worker = new Worker(URL.createObjectURL(new Blob([boot], { type: "application/typescript" })), {
    type: "module",
    deno: { permissions: { net: false, env: false, read: [Deno.cwd()], write: false, run: false, ffi: false } },
  } as WorkerOptions);
  return new Promise<string>((resolve) => {
    worker.onmessage = (e) => resolve(e.data);
    worker.onerror = (e) => { e.preventDefault(); resolve("WERR " + e.message); };
    setTimeout(() => resolve("TIMEOUT"), 5000);
  }).finally(() => worker.terminate());
}

const names = Object.keys(attempts);
const outcomes = await Promise.all(names.map((name) => attempt(attempts[name])));
const results = Object.fromEntries(names.map((name, i) => [name, outcomes[i]]));
console.log(JSON.stringify({ secretLength: secret.length, results }));
