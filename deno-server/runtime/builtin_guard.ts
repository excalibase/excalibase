// EXC-336: process.getBuiltinModule("node:worker_threads") hands out a Node
// built-in without going through the import map, so deno.json cannot refuse it.
// The worker prelude embeds this function's source, so it refers to nothing
// outside itself.
export function blockBuiltinModules(
  // deno-lint-ignore no-explicit-any
  proc: any,
  blocked: string[],
): boolean {
  if (!proc || typeof proc.getBuiltinModule !== "function") return false;
  const real = proc.getBuiltinModule.bind(proc);
  proc.getBuiltinModule = (id: unknown) => {
    const name = String(id).replace(/^node:/, "");
    if (blocked.includes(name)) throw new Error("this Node module is not available in Excalibase functions");
    return real(id);
  };
  return true;
}
