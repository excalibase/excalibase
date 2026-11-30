// EXC-336: the Cache API must not open from any worker, whatever its globals.
// It stores per-origin data on disk, shared by every request, function and
// project. A nested worker starts with fresh globals, so this goes through one,
// the way a worker made by anything user code can reach would. Run against the
// built image in CI, and under the test harness's environment.
const code = `
  try {
    const cache = await caches.open("shared");
    await cache.put("http://k/", new Response("tenant-A-secret"));
    self.postMessage("CACHE-OPEN");
  } catch (e) {
    self.postMessage(String(e).includes("Failed to create cache storage directory") ? "CACHE-CLOSED" : "UNEXPECTED " + e);
  }`;
const worker = new Worker(URL.createObjectURL(new Blob([code], { type: "application/javascript" })), {
  type: "module",
  // deno-lint-ignore no-explicit-any
  deno: { permissions: { read: false, write: false, net: false } },
} as any);
const answer = await new Promise<string>((resolve) => {
  worker.onmessage = (e) => resolve(String(e.data));
  setTimeout(() => resolve("TIMEOUT"), 5000);
});
worker.terminate();
console.log(answer);
Deno.exit(answer === "CACHE-CLOSED" ? 0 : 1);
