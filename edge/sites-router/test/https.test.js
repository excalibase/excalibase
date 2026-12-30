import { describe, expect, it } from "vitest";
import router from "../src/index.js";

// A site asked over http answers with a redirect to https on the same address (EXC-1339), as apps do.
// The scheme is the one of the connection to us, unless a proxy in front says its visitor is already on https.
const BASE = "excalibase.app";
const SCRIPT = "site-0b6f2c9e-6a51-4c07-9a3c-7f1d2e3a4b5c";
const PREVIEW = `shop--${"a".repeat(26)}.${BASE}`;
const SERVER = JSON.stringify({ script: SCRIPT, project: "proj-shop1", cpuMs: 50, subRequests: 20 });
const HSTS = "strict-transport-security";

// Only an active custom domain, with its certificate, is ever written into the table.
const HOSTS = {
  [`shop.${BASE}`]: SCRIPT,
  [PREVIEW]: SCRIPT,
  [`ssr.${BASE}`]: SERVER,
  [`paused.${BASE}`]: JSON.stringify({ ...JSON.parse(SERVER), paused: true }),
  "www.customer.com": SCRIPT,
};

function fakeEnv(answer = {}) {
  const calls = [];
  const env = {
    BASE_DOMAIN: BASE,
    ABUSE_URL: "mailto:abuse@example.com",
    OUTBOUND: "on",
    SITE_HOSTS: { async get(key) { return HOSTS[key] ?? null; } },
    SITES: {
      get() {
        return {
          async fetch(request) {
            calls.push(request.url);
            return new Response("page", { headers: { "content-type": "text/plain", ...answer } });
          },
        };
      },
    },
  };
  return { env, calls };
}

const ask = (env, url, init) => router.fetch(new Request(url, init), env);

async function expectRedirect(url, location, init) {
  const { env, calls } = fakeEnv();
  const response = await ask(env, url, init);
  expect(response.status).toBe(308);
  expect(response.headers.get("location")).toBe(location);
  expect(calls).toEqual([]);
  return response;
}

describe("a site asked over http", () => {
  for (const host of [`shop.${BASE}`, PREVIEW, `ssr.${BASE}`, `paused.${BASE}`, "www.customer.com"]) {
    it(`sends ${host} to https`, async () => {
      await expectRedirect(`http://${host}/docs/a?x=1&y=%2F`, `https://${host}/docs/a?x=1&y=%2F`);
    });
  }

  it("keeps the method of a form post", async () => {
    await expectRedirect(`http://shop.${BASE}/send`, `https://shop.${BASE}/send`, { method: "POST", body: "a=1" });
  });

  it("is remembered by a browser for a day at most", async () => {
    const response = await expectRedirect(`http://shop.${BASE}/`, `https://shop.${BASE}/`);
    // private: a cache in a proxy must not hand one visitor's redirect to the next, who may be on https.
    expect(response.headers.get("cache-control")).toBe("private, max-age=86400");
  });

  it("follows to the page and is not redirected again", async () => {
    const { env } = fakeEnv();
    const first = await ask(env, `http://shop.${BASE}/a`);
    const second = await ask(env, first.headers.get("location"));
    expect(second.status).toBe(200);
    expect(await second.text()).toBe("page");
  });

  const odd = [
    ["//evil.example/x", "//evil.example/x"],
    ["/\\evil.example", "//evil.example"],
    ["/%0d%0aSet-Cookie:a=1", "/%0d%0aSet-Cookie:a=1"],
    ["/?next=https://evil.example", "/?next=https://evil.example"],
    [`/${"a".repeat(8000)}`, `/${"a".repeat(8000)}`],
  ];
  for (const [path, kept] of odd) {
    it(`stays on its own host for ${path.slice(0, 40)}`, async () => {
      await expectRedirect(`http://shop.${BASE}${path}`, `https://shop.${BASE}${kept}`);
    });
  }

  it("drops the port, which https would not answer on", async () => {
    await expectRedirect(`http://shop.${BASE}:8080/a`, `https://shop.${BASE}/a`);
  });

  it("is redirected when a header does not say https", async () => {
    for (const headers of [{ "x-forwarded-proto": "http" }, { "x-forwarded-proto": "http, https" },
      { "x-forwarded-proto": "" }, { "cf-visitor": '{"scheme":"http"}' }, { "cf-visitor": "https" }]) {
      await expectRedirect(`http://shop.${BASE}/`, `https://shop.${BASE}/`, { headers });
    }
  });
});

// The customer's own proxy or CDN in front: the visitor is on https, the proxy asks us over http. A redirect
// would send the visitor to the address they are on, for ever.
describe("a site behind a proxy that fetches over http", () => {
  const says = [{ "x-forwarded-proto": "https" }, { "x-forwarded-proto": "HTTPS, http" }, { "x-forwarded-proto": "https , http" },
    { "cf-visitor": '{"scheme":"https"}' }];
  for (const headers of says) {
    it(`serves the page to a visitor on https (${Object.entries(headers)[0].join(": ")})`, async () => {
      const { env, calls } = fakeEnv();
      const response = await ask(env, "http://www.customer.com/p?x=1", { headers });
      expect(response.status).toBe(200);
      expect(response.headers.get("location")).toBeNull();
      expect(calls).toEqual(["http://www.customer.com/p?x=1"]);
    });
  }

  it("still answers 404 for a host that is not in the table", async () => {
    const { env } = fakeEnv();
    const response = await ask(env, "http://not-yet.customer.com/", { headers: { "x-forwarded-proto": "https" } });
    expect(response.status).toBe(404);
  });
});

describe("what stays as it was", () => {
  it("serves https whatever a header claims, so there is no loop", async () => {
    const { env, calls } = fakeEnv();
    const response = await ask(env, `https://shop.${BASE}/`, { headers: { "x-forwarded-proto": "http" } });
    expect(response.status).toBe(200);
    expect(calls).toHaveLength(1);
  });

  it("leaves a certificate check on http", async () => {
    for (const host of [`shop.${BASE}`, "www.customer.com"]) {
      const { env, calls } = fakeEnv();
      const response = await ask(env, `http://${host}/.well-known/acme-challenge/token`);
      expect(response.status).toBe(200);
      expect(calls).toEqual([`http://${host}/.well-known/acme-challenge/token`]);
    }
  });

  it("redirects a path that only looks like a certificate check", async () => {
    await expectRedirect(`http://shop.${BASE}/.well-known/acme-challenge-x`, `https://shop.${BASE}/.well-known/acme-challenge-x`);
    await expectRedirect(`http://shop.${BASE}/.well-known/acme-challenge/%2e%2e/%2e%2e/admin`, `https://shop.${BASE}/admin`);
  });

  it("does not send a domain that is not routed yet to https", async () => {
    for (const host of ["not-yet.customer.com", `nobody.${BASE}`, BASE]) {
      const { env } = fakeEnv();
      const response = await ask(env, `http://${host}/`);
      expect(response.status).toBe(404);
      expect(response.headers.get("location")).toBeNull();
      expect(response.headers.get(HSTS)).toBeNull();
    }
  });

  it("answers an unconfigured router as unavailable, not with a redirect", async () => {
    const response = await ask({}, `http://shop.${BASE}/`);
    expect(response.status).toBe(503);
  });
});

describe("Strict-Transport-Security", () => {
  for (const host of [`shop.${BASE}`, PREVIEW, "www.customer.com"]) {
    it(`is one day, for ${host} alone`, async () => {
      const { env } = fakeEnv();
      expect((await ask(env, `https://${host}/`)).headers.get(HSTS)).toBe("max-age=86400");
    });
  }

  it("replaces a longer one, or one for subdomains, that a site's code sends", async () => {
    const { env } = fakeEnv({ [HSTS]: "max-age=63072000; includeSubDomains; preload" });
    expect((await ask(env, `https://ssr.${BASE}/`)).headers.get(HSTS)).toBe("max-age=86400");
  });
});
