import { assertEquals, assertThrows } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { loadRuntimeSecret, revokeSecretFileRead, RUNTIME_SECRET_PATH } from "../runtime/runtime_secret.ts";

const env = (vars: Record<string, string>) => ({ get: (name: string) => vars[name] });
const files = (content: Record<string, string>) => (path: string) => {
  if (!(path in content)) throw new Deno.errors.NotFound(path);
  return content[path];
};

Deno.test("the secret is read from the file the platform names, without its trailing newline", () => {
  assertEquals(loadRuntimeSecret(env({ RUNTIME_SECRET_FILE: RUNTIME_SECRET_PATH }), files({ [RUNTIME_SECRET_PATH]: "s3cret\n" })), "s3cret");
});

Deno.test("the file is the only place the secret comes from: a RUNTIME_SECRET beside it refuses the start", () => {
  assertThrows(
    () => loadRuntimeSecret(env({ RUNTIME_SECRET_FILE: RUNTIME_SECRET_PATH, RUNTIME_SECRET: "leak" }), files({ [RUNTIME_SECRET_PATH]: "s3cret" })),
    Error,
    "RUNTIME_SECRET must not be set",
  );
});

Deno.test("a missing or empty secret file refuses the start", () => {
  assertThrows(() => loadRuntimeSecret(env({ RUNTIME_SECRET_FILE: RUNTIME_SECRET_PATH }), files({})), Error, "cannot read");
  assertThrows(() => loadRuntimeSecret(env({ RUNTIME_SECRET_FILE: RUNTIME_SECRET_PATH }), files({ [RUNTIME_SECRET_PATH]: "\n" })), Error, "is empty");
});

Deno.test("with no file, the environment is not read unless the operator says so", () => {
  assertThrows(() => loadRuntimeSecret(env({ RUNTIME_SECRET: "s3cret" }), files({})), Error, "RUNTIME_SECRET_FILE");
  assertEquals(loadRuntimeSecret(env({ RUNTIME_SECRET: "s3cret", RUNTIME_SECRET_FROM_ENV: "1" }), files({})), "s3cret");
  assertThrows(() => loadRuntimeSecret(env({ RUNTIME_SECRET_FROM_ENV: "1" }), files({})), Error, "RUNTIME_SECRET is required");
  assertThrows(() => loadRuntimeSecret(env({ RUNTIME_SECRET: "s3cret", RUNTIME_SECRET_FROM_ENV: "true" }), files({})), Error, "RUNTIME_SECRET_FILE");
});

Deno.test("the file is trimmed of surrounding whitespace and a blank one is empty", () => {
  const read = (content: string) => loadRuntimeSecret(env({ RUNTIME_SECRET_FILE: RUNTIME_SECRET_PATH }), files({ [RUNTIME_SECRET_PATH]: content }));
  assertEquals(read("s3cret\r\n"), "s3cret");
  assertEquals(read("  s3cret \n\n"), "s3cret");
  assertThrows(() => read("  \n\n"), Error, "is empty");
});

Deno.test("the main thread gives up its right to read the secret file once it has the secret", () => {
  const revoked: string[] = [];
  revokeSecretFileRead(env({ RUNTIME_SECRET_FILE: RUNTIME_SECRET_PATH }), (path) => revoked.push(path));
  assertEquals(revoked, [RUNTIME_SECRET_PATH]);
  revokeSecretFileRead(env({ RUNTIME_SECRET: "x", RUNTIME_SECRET_FROM_ENV: "1" }), (path) => revoked.push(path));
  assertEquals(revoked.length, 1);
});
