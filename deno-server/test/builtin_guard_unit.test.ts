import { assertEquals, assertThrows } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { blockBuiltinModules } from "../runtime/builtin_guard.ts";

const BLOCKED = ["worker_threads", "cluster", "module", "child_process"];

Deno.test("blocked built-ins throw by either name, everything else passes through", () => {
  const asked: string[] = [];
  const proc = { getBuiltinModule: (id: string) => { asked.push(id); return { id }; } };
  assertEquals(blockBuiltinModules(proc, BLOCKED), true);
  for (const id of ["node:worker_threads", "worker_threads", "node:cluster", "node:module", "child_process"]) {
    assertThrows(() => proc.getBuiltinModule(id), Error, "not available");
  }
  assertEquals(proc.getBuiltinModule("node:fs"), { id: "node:fs" });
  assertEquals(proc.getBuiltinModule("path"), { id: "path" });
  assertEquals(asked, ["node:fs", "path"]);
});

Deno.test("a process without getBuiltinModule is left alone", () => {
  assertEquals(blockBuiltinModules({}, BLOCKED), false);
  assertEquals(blockBuiltinModules(undefined, BLOCKED), false);
});
