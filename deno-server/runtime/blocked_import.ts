// EXC-336: modules a function must not load. They start threads (worker_threads,
// cluster) or hand out `require` (module), which is the way round the cap on
// workers per request and round everything the import map says about the rest.
// deno.json maps them here, so importing one throws.
throw new Error("this Node module is not available in Excalibase functions");
