// EXC-336: node:process and process map here (deno.json), so a named import
// such as `import { getBuiltinModule } from "node:process"` gets the guarded
// process object the worker prelude set up, not the unguarded original.
// Written as .mjs and without imports: it is loaded inside the worker with a
// read grant for this one file.
const proc = globalThis.process;
export default proc;
export const {
  abort, allowedNodeEnvironmentFlags, arch, argv, argv0, chdir, config, cpuUsage, cwd, emitWarning,
  env, execArgv, execPath, exit, features, getBuiltinModule, hrtime, kill, memoryUsage, nextTick,
  pid, platform, ppid, release, stderr, stdin, stdout, title, umask, uptime, version, versions,
  addListener, emit, listeners, off, on, once, removeListener, removeAllListeners,
} = proc;
