// EXC-965: where the runtime's shared secret comes from. The platform writes it to a file only this
// container mounts, so it is in no container configuration an engine client can read. The
// environment is a fallback the operator must ask for (RUNTIME_SECRET_FROM_ENV=1).

/** Where the platform mounts the secret. The image grants the main thread this path alone to read it; workers get no access to it. */
export const RUNTIME_SECRET_PATH = "/run/secrets/runtime-secret";

interface Env {
  get(name: string): string | undefined;
}

/**
 * Withdraws the main thread's own right to read the secret file. A module loaded from a blob URL the
 * main thread created resolves its imports with the main thread's grants, not the worker's, so a
 * function whose blob moved to the main thread could `import` the file while the main thread may read
 * it. The runtime makes the blob inside the worker today; this is defence in depth.
 */
export function revokeSecretFileRead(env: Env, revoke: (path: string) => void): void {
  const file = env.get("RUNTIME_SECRET_FILE");
  if (file) revoke(file);
}

/** The secret, or an error that stops the start: a runtime with no secret answers anyone who can reach it. */
export function loadRuntimeSecret(env: Env, readFile: (path: string) => string): string {
  const file = env.get("RUNTIME_SECRET_FILE");
  const fromEnv = env.get("RUNTIME_SECRET");
  if (file) {
    if (fromEnv) throw new Error("RUNTIME_SECRET must not be set when RUNTIME_SECRET_FILE is: the secret would sit in the environment too");
    return nonEmpty(readSecretFile(file, readFile), `${file} is empty`);
  }
  if (env.get("RUNTIME_SECRET_FROM_ENV") !== "1") {
    throw new Error("RUNTIME_SECRET_FILE is required (set RUNTIME_SECRET_FROM_ENV=1 to read RUNTIME_SECRET from the environment instead)");
  }
  return nonEmpty(fromEnv ?? "", "RUNTIME_SECRET is required");
}

function readSecretFile(path: string, readFile: (path: string) => string): string {
  try {
    return readFile(path).trim();
  } catch (err) {
    throw new Error(`cannot read the runtime secret file ${path}: ${err instanceof Error ? err.message : String(err)}`);
  }
}

function nonEmpty(value: string, message: string): string {
  if (value === "") throw new Error(message);
  return value;
}

/**
 * Reads the secret and withdraws the main thread's right to read its file, in that order, before any
 * worker exists. server.ts calls this and nothing else touches the file.
 */
export function loadAndSealRuntimeSecret(env: Env, readFile: (path: string) => string, revoke: (path: string) => void): string {
  const secret = loadRuntimeSecret(env, readFile);
  revokeSecretFileRead(env, revoke);
  return secret;
}
