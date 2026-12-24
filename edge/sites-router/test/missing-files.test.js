import { describe, expect, it } from "vitest";
import router from "../src/index.js";

const BASE = "excalibase.app";
const SCRIPT = "site-0b6f2c9e-6a51-4c07-9a3c-7f1d2e3a4b5c";
const START_PAGE = "<h1>start</h1>";

// A static site's Worker in single-page-app mode: any path it has no file for is
// answered with the start page and 200 (EXC-1229).
function envAnswering(answer, value = SCRIPT) {
  return {
    BASE_DOMAIN: BASE,
    OUTBOUND: {},
    SITE_HOSTS: { get: async () => value },
    SITES: { get: () => ({ fetch: async () => answer() }) },
  };
}

const startPage = () => new Response(START_PAGE, { status: 200, headers: { "content-type": "text/html; charset=utf-8" } });

function get(path, dest, env = envAnswering(startPage), host = `shop.${BASE}`) {
  const headers = dest === undefined ? {} : { "sec-fetch-dest": dest };
  return router.fetch(new Request(`https://${host}${path}`, { headers }), env);
}

describe("a file a static site does not have", () => {
  it.each(["script", "style", "worker", "sharedworker", "serviceworker", "font", "image", "audio", "video", "track", "manifest", "audioworklet", "paintworklet", "json", "xslt"])(
    "is a 404 nothing keeps when the browser asks for a %s", async (dest) => {
      const response = await get("/assets/app-1a2b", dest);
      expect(response.status).toBe(404);
      expect(response.headers.get("cache-control")).toBe("no-store");
      expect(response.headers.get("content-type")).toBe("text/plain; charset=utf-8");
      expect(response.headers.get("x-content-type-options")).toBe("nosniff");
      expect(await response.text()).not.toContain("start");
    });

  it.each(["/assets/index-4f2a.js", "/assets/chunk.mjs", "/a/b.css", "/logo.PNG", "/f/inter.woff2", "/app.js.map", "/m.wasm", "/site.webmanifest", "/data.json?v=2"])(
    "is a 404 for %s from a client that says no destination", async (path) => {
      expect((await get(path)).status).toBe(404);
    });
});

describe("a page address", () => {
  it.each(["/", "/dashboard", "/users/john.doe", "/docs/v1.2", "/releases/2.0.html", "/a.js/settings"])(
    "%s still gets the start page without a destination header", async (path) => {
      const response = await get(path);
      expect(response.status).toBe(200);
      expect(await response.text()).toBe(START_PAGE);
    });

  it.each(["document", "iframe", "frame", "empty", "object", "embed"])(
    "gets the start page when the browser asks as %s, whatever its name ends in", async (dest) => {
      expect((await get("/report/main.js", dest)).status).toBe(200);
    });
});

describe("answers that are not the start page are the site's own", () => {
  it("leaves a file that exists alone", async () => {
    const env = envAnswering(() => new Response("x()", { headers: { "content-type": "text/javascript" } }));
    const response = await get("/assets/index.js", "script", env);
    expect(response.status).toBe(200);
    expect(await response.text()).toBe("x()");
  });

  it("leaves a site's own 404 page alone", async () => {
    const env = envAnswering(() => new Response("gone", { status: 404, headers: { "content-type": "text/html" } }));
    expect(await (await get("/assets/index.js", "script", env)).text()).toBe("gone");
  });

  it("leaves a revalidation alone", async () => {
    const env = envAnswering(() => new Response(null, { status: 304 }));
    expect((await get("/assets/index.js", "script", env)).status).toBe(304);
  });

  it("never second-guesses a server site's code", async () => {
    const entry = JSON.stringify({ script: SCRIPT, project: "proj-1", cpuMs: 50, subRequests: 10 });
    const response = await get("/feed.json", "script", envAnswering(startPage, entry));
    expect(response.status).toBe(200);
    expect(await response.text()).toBe(START_PAGE);
  });

  it("keeps a preview out of search engines on the 404 too", async () => {
    const host = `shop--${"a".repeat(26)}.${BASE}`;
    const response = await get("/assets/index.js", "script", envAnswering(startPage), host);
    expect(response.status).toBe(404);
    expect(response.headers.get("x-robots-tag")).toBe("noindex, nofollow");
  });
});
