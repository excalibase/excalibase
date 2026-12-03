// EXC-965: where the runtime's shared secret comes from. The platform writes it to a file only this
// container mounts, so it is in no container configuration an engine client can read. The
// environment is a fallback the operator must ask for (RUNTIME_SECRET_FROM_ENV=1).

/** Where the platform mounts the secret. The image grants the main thread this path alone to read it; workers get no access to it. */
export const RUNTIME_SECRET_PATH = "/run/secrets/runtime-secret";

interface Env {
  get(name: string): string | undefined;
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
    return readFile(path).replace(/\r?\n$/, "");
  } catch (err) {
    throw new Error(`cannot read the runtime secret file ${path}: ${err instanceof Error ? err.message : String(err)}`);
  }
}

function nonEmpty(value: string, message: string): string {
  if (value === "") throw new Error(message);
  return value;
}
