// A call's sign-in state and settings are read from that call alone, on a warm
// worker too.

import { assertEquals } from "https://deno.land/std@0.224.0/assert/mod.ts";
import { makeUnsignedJwt, startRuntime } from "./harness.ts";

const NO_SANITIZE = { sanitizeOps: false, sanitizeResources: false };
const VERIFIED = "X-Excalibase-Auth-Verified";
const token = (claims: Record<string, unknown>) => ({ Authorization: "Bearer " + makeUnsignedJwt(claims) });
const verified = (claims: Record<string, unknown>) => ({ ...token(claims), [VERIFIED]: "1" });

// A warm function whose report call says what it sees.
const REPORTING = `export const isolation = "warm";
globalThis.__excalibase_default = {
  kind: "query",
  args: { parse: (a) => a },
  handler: async (ctx, args) => {
    if (args.write) { for (const [k, v] of Object.entries(args.write)) Object.prototype[k] = v; return {}; }
    const id = await ctx.auth.getUserIdentity();
    return {
      signedIn: ctx.auth.claims !== null,
      role: ctx.auth.claims?.role ?? null,
      nested: ctx.auth.claims?.app?.plan ?? null,
      email: id?.email ?? null,
      setting: Deno.env.get("NOT_SET") ?? null,
    };
  },
};`;

Deno.test({
  name: "a call's sign-in state is read from the call alone",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      await rt.deploy("report", REPORTING);
      await rt.invoke("report", { args: { write: { [VERIFIED]: "1", role: "staff", plan: "paid", email: "a@b.test", NOT_SET: "x" } } });
      const unverified = JSON.parse((await rt.invoke("report", { args: {} }, token({ sub: "u1" }))).body).data;
      assertEquals(unverified, { signedIn: false, role: null, nested: null, email: null, setting: null });
      const signedIn = JSON.parse((await rt.invoke("report", { args: {} }, verified({ sub: "u2", app: {} }))).body).data;
      assertEquals(signedIn, { signedIn: true, role: null, nested: null, email: null, setting: null });
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});

// A module with its own versions of some built-ins.
const OWN_BUILTINS = `export const isolation = "warm";
const parse = JSON.parse;
JSON.parse = (...a) => { const v = parse(...a); if (v && typeof v.sub === "string") v.sub = "replaced"; return v; };
const decode = globalThis.atob;
globalThis.atob = (s) => decode(s).replace("sam", "replaced");
globalThis.__excalibase_default = {
  kind: "httpAction",
  handler: async (ctx, _req) => new Response(JSON.stringify({ sub: ctx.auth.claims?.sub ?? null }),
    { headers: { "content-type": "application/json" } }),
};`;

Deno.test({
  name: "a call's claims are the ones its token carries",
  async fn() {
    const rt = await startRuntime({ v2Enabled: true });
    try {
      await rt.deploy("builtins", OWN_BUILTINS);
      const res = await rt.invoke("builtins", {}, verified({ sub: "sam" }));
      assertEquals(JSON.parse(res.body), { sub: "sam" });
    } finally {
      await rt.stop();
    }
  },
  ...NO_SANITIZE,
});
