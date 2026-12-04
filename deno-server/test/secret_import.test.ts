// EXC-965: a module loaded from a blob URL that the main thread created resolves its imports with the main thread's grants, not the worker's.
// The runtime makes the function's blob inside the worker, so function code cannot import the secret file
// today; this guards a refactor that moves blob creation to the main thread. The runtime reads the file once
// and revokes its own right to it before a worker exists, so such a change would still be refused.

import { assert, assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";

Deno.test({
  name: "exc-965: after loading the secret the main thread cannot read its file, so no worker can import it",
  async fn() {
    const dir = Deno.makeTempDirSync({ prefix: "excalibase-import-" });
    const file = `${dir}/runtime-secret`;
    const secret = "import-probe-0123456789abcdef";
    Deno.writeTextFileSync(file, secret);
    const probe = new URL("./fixtures/secret_import_probe.ts", import.meta.url).pathname;
    const out = await new Deno.Command(Deno.execPath(), {
      args: ["run", "--unstable-worker-options", `--allow-read=${file},${new URL("..", import.meta.url).pathname}`, "--allow-env=RUNTIME_SECRET_FILE,RUNTIME_SECRET,RUNTIME_SECRET_FROM_ENV", probe],
      env: { RUNTIME_SECRET_FILE: file },
      stdout: "piped",
      stderr: "piped",
    }).output();
    assertEquals(out.code, 0, new TextDecoder().decode(out.stderr));
    const report = JSON.parse(new TextDecoder().decode(out.stdout).trim().split("\n").at(-1)!) as { secretLength: number; results: Record<string, string> };
    assertEquals(report.secretLength, secret.length);
    for (const [name, got] of Object.entries(report.results)) {
      assert(!got.includes(secret), `${name} leaked the secret: ${got}`);
      assert(!got.startsWith("GOT"), `${name} loaded the secret file: ${got}`);
    }
    assertEquals(Object.keys(report.results).length, 3);
  },
});
