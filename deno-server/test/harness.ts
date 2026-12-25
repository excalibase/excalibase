// Test harness — spawns the Deno runtime server as a subprocess with a
// random port, exposes a small HTTP client tuned to the runtime protocol,
// and tears the subprocess down on .stop(). Each test that needs a runtime
// starts/stops its own instance so port collisions and shared state can't
// affect siblings.

import { delay } from "https://deno.land/std@0.224.0/async/delay.ts";

export interface RuntimeOptions {
  /** Further settings of the runtime, by their environment names. */
  env?: Record<string, string>;
  v2Enabled?: boolean;
  allowedHosts?: string;
  /**
   * If set, EXCALIBASE_PROVISIONING_URL is wired so the runtime's metadata
   * capture path posts callbacks back to this URL. Phase 2 metadata tests
   * stand up a mock provisioning server and pass its URL here.
   */
  provisioningUrl?: string;
  /**
   * EXC-569: how long a stopped runtime keeps serving. Tests default to 0 so
   * stop() stays fast.
   */
  shutdownDrainMs?: number;
  /**
   * Run with the image's own --allow-env list (read from the Dockerfile)
   * instead of all of the environment, so code reading a variable the image
   * does not grant fails here as it does in production (EXC-625).
   */
  imageEnvPermissions?: boolean;
  /**
   * EXC-965: hand the runtime its secret as the platform does, in a file named by RUNTIME_SECRET_FILE,
   * with no RUNTIME_SECRET in its environment.
   */
  secretFile?: boolean;
  /** EXC-336: EXCALIBASE_MAX_REQUEST_WORKERS, the cap on per-request workers. */
  maxRequestWorkers?: number;
  /** EXCALIBASE_INVOKE_TIMEOUT_MS, so a stuck handler is reaped in test time. */
  invokeTimeoutMs?: number;
  /** EXC-339: EXCALIBASE_WARM_IDLE_TTL_MS, a string so a bad value can be tried. */
  warmIdleTtlMs?: number | string;
  /** EXCALIBASE_MAX_QUEUED_REQUESTS, the bound on requests waiting for a worker. */
  maxQueuedRequests?: number;
  /** EXCALIBASE_MEMORY_LIMIT_BYTES, the limit the platform tells the runtime it runs under. */
  memoryLimitBytes?: number | string;
}

export interface RuntimeHandle {
  port: number;
  secret: string;
  /** Where the runtime's secret file is, when it was started with one. */
  secretFilePath?: string;
  baseUrl: string;
  deploy: (id: string, code: string, secrets?: Record<string, string>) => Promise<Response>;
  invoke: (id: string, body: unknown, headers?: Record<string, string>) => Promise<{
    status: number;
    headers: Record<string, string>;
    body: string;
  }>;
  raw: (path: string, init?: RequestInit) => Promise<Response>;
  signal: (sig: Deno.Signal) => void;
  /** Resolves true once the process has exited, false after timeoutMs. */
  exited: (timeoutMs: number) => Promise<boolean>;
  stop: () => Promise<void>;
}

const SECRET = "test-runtime-secret";

let sharedDenoDir: string | undefined;

/**
 * A DENO_DIR like the image's: every cache entry points at the real one so
 * modules are still found, but `location_data` (where the Cache API keeps its
 * per-origin data) is an empty directory nothing can write to.
 */
function denoDirWithClosedLocationData(): string {
  if (sharedDenoDir) return sharedDenoDir;
  const info = new Deno.Command(Deno.execPath(), { args: ["info", "--json"], stdout: "piped" }).outputSync();
  const real = (JSON.parse(new TextDecoder().decode(info.stdout)) as { denoDir: string }).denoDir;
  const dir = Deno.makeTempDirSync({ prefix: "excalibase-denodir-" });
  for (const entry of Deno.readDirSync(real)) {
    if (entry.name !== "location_data") Deno.symlinkSync(`${real}/${entry.name}`, `${dir}/${entry.name}`);
  }
  Deno.mkdirSync(`${dir}/location_data`);
  Deno.chmodSync(`${dir}/location_data`, 0o500);
  sharedDenoDir = dir;
  return dir;
}

/**
 * The environment the image gives the runtime for the Cache API: no writable
 * TMPDIR (older Deno keeps the cache there) and no writable location_data
 * (newer Deno does). HARNESS_WRITABLE_CACHE=1 leaves both open, to show a test
 * fails without them.
 */
export function cacheClosedEnv(): Record<string, string> {
  if (Deno.env.get("HARNESS_WRITABLE_CACHE") === "1") return {};
  return { TMPDIR: "/nonexistent", DENO_DIR: denoDirWithClosedLocationData() };
}
const DOCKERFILE_PATH = new URL("../Dockerfile", import.meta.url).pathname;

/** The --allow-env flag the runtime image starts with. */
export function imageAllowEnvFlag(): string {
  const cmd = Deno.readTextFileSync(DOCKERFILE_PATH).split("\n").find((line) => line.startsWith("CMD "));
  if (!cmd) throw new Error("Dockerfile has no CMD");
  const flag = (JSON.parse(cmd.slice(4)) as string[]).find((arg) => arg.startsWith("--allow-env="));
  if (!flag) throw new Error("Dockerfile CMD grants no --allow-env list");
  return flag;
}
const SERVER_PATH = new URL("../server.ts", import.meta.url).pathname;

/** What the main thread reads in the image: the runtime's own files, the vendored lib, Deno's cache, the secret. */
function scopedReads(secretFile: string): string[] {
  const info = new Deno.Command(Deno.execPath(), { args: ["info", "--json"], stdout: "piped" }).outputSync();
  const denoDir = (JSON.parse(new TextDecoder().decode(info.stdout)) as { denoDir: string }).denoDir;
  const vendor = Deno.realPathSync("./vendor/excalibase-server");
  return [SERVER_PATH.replace(/\/server\.ts$/, ""), vendor, Deno.realPathSync(denoDir), denoDirWithClosedLocationData(), secretFile];
}

// pickPort picks an ephemeral port. Bind+release is racy but acceptable for
// tests — we retry once on EADDRINUSE inside the spawn loop.
async function pickPort(): Promise<number> {
  const l = Deno.listen({ port: 0 });
  const p = (l.addr as Deno.NetAddr).port;
  l.close();
  await delay(10);
  return p;
}

export async function startRuntime(opts: RuntimeOptions = {}): Promise<RuntimeHandle> {
  const port = await pickPort();
  const env: Record<string, string> = {
    PORT: String(port),
    EXCALIBASE_SHUTDOWN_DRAIN_MS: String(opts.shutdownDrainMs ?? 0),
    ...cacheClosedEnv(),
    // The platform always says the memory limit; tests run as a roomy pod.
    EXCALIBASE_MEMORY_LIMIT_BYTES: String(512 * 1024 * 1024),
  };
  Object.assign(env, opts.env ?? {});
  if (opts.secretFile) {
    const dir = Deno.makeTempDirSync({ prefix: "excalibase-secret-" });
    Deno.writeTextFileSync(`${dir}/runtime-secret`, `${SECRET}\n`);
    env.RUNTIME_SECRET_FILE = `${dir}/runtime-secret`;
  } else {
    env.RUNTIME_SECRET = SECRET;
    env.RUNTIME_SECRET_FROM_ENV = "1";
  }
  if (opts.v2Enabled) env.EXCALIBASE_FUNCTIONS_V2 = "1";
  if (opts.allowedHosts) env.ALLOWED_HOSTS = opts.allowedHosts;
  if (opts.invokeTimeoutMs) env.EXCALIBASE_INVOKE_TIMEOUT_MS = String(opts.invokeTimeoutMs);
  if (opts.memoryLimitBytes !== undefined) env.EXCALIBASE_MEMORY_LIMIT_BYTES = String(opts.memoryLimitBytes);
  if (opts.warmIdleTtlMs !== undefined) env.EXCALIBASE_WARM_IDLE_TTL_MS = String(opts.warmIdleTtlMs);
  if (opts.maxQueuedRequests) env.EXCALIBASE_MAX_QUEUED_REQUESTS = String(opts.maxQueuedRequests);
  if (opts.maxRequestWorkers) env.EXCALIBASE_MAX_REQUEST_WORKERS = String(opts.maxRequestWorkers);
  if (opts.provisioningUrl) env.EXCALIBASE_PROVISIONING_URL = opts.provisioningUrl;

  const cmd = new Deno.Command(Deno.execPath(), {
    args: [
      "run",
      "--allow-net",
      opts.imageEnvPermissions ? imageAllowEnvFlag() : "--allow-env",
      // The main thread reads the vendored lib and Deno's module cache.
      // Workers remain read-limited (--allow-read here applies to the parent
      // process, not the worker permissions object passed to `new Worker`).
      // With a secret file the main thread is scoped as the image scopes it: the runtime revokes its
      // own right to the file after reading it, and a blanket grant would hide that.
      opts.secretFile ? `--allow-read=${scopedReads(env.RUNTIME_SECRET_FILE).join(",")}` : "--allow-read",
      "--unstable-worker-options",
      SERVER_PATH,
    ],
    env,
    stdout: "piped",
    stderr: "piped",
  });
  const child = cmd.spawn();

  const baseUrl = `http://127.0.0.1:${port}`;
  // Wait for /health to come up, up to 10s.
  const deadline = Date.now() + 10_000;
  let ready = false;
  while (Date.now() < deadline) {
    try {
      const r = await fetch(`${baseUrl}/health`);
      if (r.ok) {
        await r.body?.cancel();
        ready = true;
        break;
      }
      await r.body?.cancel();
    } catch (_) {
      // Server not up yet, keep trying.
    }
    await delay(100);
  }
  if (!ready) {
    try { child.kill("SIGTERM"); } catch (_) { /* ignore */ }
    // Drain stderr to surface the boot error.
    let errText = "";
    try {
      const reader = child.stderr.getReader();
      const { value } = await reader.read();
      errText = value ? new TextDecoder().decode(value) : "";
      reader.releaseLock();
    } catch (_) { /* ignore */ }
    throw new Error(`runtime failed to start on :${port}: ${errText.slice(0, 500)}`);
  }

  // Drain stdout/stderr in the background so the subprocess buffers don't fill.
  // When `HARNESS_VERBOSE=1` we forward the bytes to our own stderr so test
  // authors can see runtime logs while debugging without keeping a custom
  // patched harness around. Off by default to keep CI output tidy.
  const verbose = Deno.env.get("HARNESS_VERBOSE") === "1";
  const drain = async (stream: ReadableStream<Uint8Array>) => {
    const reader = stream.getReader();
    try {
      while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        if (verbose && value) await Deno.stderr.write(value);
      }
    } catch (_) { /* ignore */ }
  };
  void drain(child.stdout);
  void drain(child.stderr);

  const headers = (extra?: Record<string, string>): Record<string, string> => ({
    "Content-Type": "application/json",
    "X-Runtime-Secret": SECRET,
    ...(extra ?? {}),
  });

  return {
    port,
    secret: SECRET,
    secretFilePath: env.RUNTIME_SECRET_FILE,
    baseUrl,
    deploy: (id, code, secrets = {}) =>
      fetch(`${baseUrl}/deploy`, {
        method: "POST",
        headers: headers(),
        body: JSON.stringify({ id, code, secrets }),
      }),
    invoke: async (id, body, extraHeaders = {}) => {
      // Retry once on ECONNRESET — the Deno runtime occasionally drops
      // a connection mid-response when spawning a Worker under load. The
      // request is idempotent (POST /invoke with the same body), so a
      // single retry is safe and removes the flake without papering over
      // real failures (which surface on the second attempt unchanged).
      const doFetch = () => fetch(`${baseUrl}/invoke/${id}`, {
        method: "POST",
        headers: headers(),
        body: JSON.stringify({
          method: "POST",
          url: `/invoke/${id}`,
          headers: extraHeaders,
          body: typeof body === "string" ? body : JSON.stringify(body),
        }),
      });
      let res: Response;
      try {
        res = await doFetch();
      } catch (e) {
        const msg = (e instanceof Error ? e.message : String(e)) ?? "";
        if (!/ECONNRESET|connection (reset|closed)/i.test(msg)) throw e;
        await delay(50);
        res = await doFetch();
      }
      const json = await res.json() as {
        status?: number;
        headers?: Record<string, string>;
        body?: string;
        error?: string;
      };
      if (json.error) {
        return { status: res.status, headers: {}, body: json.error };
      }
      return {
        status: json.status ?? 0,
        headers: json.headers ?? {},
        body: json.body ?? "",
      };
    },
    raw: (path, init) => fetch(`${baseUrl}${path}`, init),
    signal: (sig) => child.kill(sig),
    exited: async (timeoutMs) => {
      let done = false;
      await Promise.race([child.status.then(() => { done = true; }), delay(timeoutMs)]);
      return done;
    },
    stop: async () => {
      try { child.kill("SIGTERM"); } catch (_) { /* ignore */ }
      // Wait up to 5s for graceful shutdown; if still alive, SIGKILL.
      let exited = false;
      try {
        await Promise.race([
          child.status.then(() => { exited = true; }),
          delay(5_000),
        ]);
      } catch (_) { /* ignore */ }
      if (!exited) {
        try { child.kill("SIGKILL"); } catch (_) { /* ignore */ }
        try { await Promise.race([child.status, delay(2_000)]); } catch (_) { /* ignore */ }
      }
      // Small grace so the OS releases the port (TIME_WAIT) before the next
      // test in the suite calls pickPort() and reuses the same number.
      await delay(100);
    },
  };
}

// makeUnsignedJwt builds a header.payload.signature triplet whose signature
// is bogus — fine for the worker since it only decodes the payload via
// jose.decodeJwt (the Go gateway already verified signature upstream).
export function makeUnsignedJwt(claims: Record<string, unknown>): string {
  const header = { alg: "ES256", typ: "JWT" };
  const enc = (obj: unknown) =>
    btoa(JSON.stringify(obj))
      .replace(/=+$/, "")
      .replace(/\+/g, "-")
      .replace(/\//g, "_");
  return `${enc(header)}.${enc(claims)}.bogus-signature`;
}
