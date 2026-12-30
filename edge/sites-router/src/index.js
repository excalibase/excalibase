// Sites router (EXC-353, ADR 0043): <site>.<BASE_DOMAIN> → that site's user
// Worker in the Workers for Platforms dispatch namespace; previews (EXC-660)
// are <site>--<random>.<BASE_DOMAIN> → their own Worker the same way.
//
// Bindings (set by deploy.sh):
//   SITES        dispatch namespace holding one `site-<site id>` Worker per site
//   SITE_HOSTS   KV: hostname → script name (static site), or a JSON entry
//                {script, project, cpuMs, subRequests, paused} (server site, EXC-661),
//                written by the platform (server-go/internal/sites RouteEntry; fixtures
//                in server-go/internal/sites/testdata/router-entry-*)
//   BASE_DOMAIN  the user-content domain, e.g. excalibase.app
//   ABUSE_URL    https: or mailto: link shown on the 404 page
//   OUTBOUND     set when the namespace has the outbound Worker bound (deploy.sh --outbound)

// Same shape the platform accepts for a site name (server-go/internal/sites ValidateName).
const SITE_LABEL = /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/;
// The platform names a site's Worker "site-" + its id; script names stop at 63 characters.
const SITE_SCRIPT = /^site-[a-z0-9][a-z0-9-]{0,57}$/;
// A customer's own hostname (EXC-614): the platform writes it into SITE_HOSTS
// only once Cloudflare for SaaS reports it and its certificate active.
const CUSTOM_HOSTNAME = /^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$/;
// A preview (EXC-660): up to 30 characters of the site's name, "--", then 128
// random bits in lowercase base32. A site name never holds "--", so the two never collide.
const PREVIEW_LABEL = /^[a-z0-9](?:[a-z0-9-]{0,28}[a-z0-9])?--[a-z2-7]{26}$/;
const INTERNAL_HEADER_PREFIX = "x-excalibase-";
// Headers a server site's code may not answer with: ours, and Cloudflare's own.
const RESERVED_RESPONSE_PREFIXES = [INTERNAL_HEADER_PREFIX, "cf-"];
// The platform's project ids: one path segment, nothing to escape.
const PROJECT_ID = /^[A-Za-z0-9_-]{1,64}$/;
// Cloudflare's own ceilings for one request of a user Worker.
const MAX_CPU_MS = 300000;
const MAX_SUBREQUESTS = 10000;
// How long a browser keeps to https for one host, and remembers the redirect there: a day, for now.
const HTTPS_MEMORY_SECONDS = 86400;
// A certificate is checked over http, before https may work.
const CERTIFICATE_CHECK_PATH = "/.well-known/acme-challenge/";
// KV's minimum: an unrouted host keeps serving for at most this long. KV bills
// each get the same whether it is answered from cache or not.
const LOOKUP_CACHE_SECONDS = 30;
// What a browser asks for as a part of a page; a start page is never the answer to one (EXC-1229).
const FILE_DESTINATIONS = new Set(["audio", "audioworklet", "font", "image", "json", "manifest", "paintworklet",
  "script", "serviceworker", "sharedworker", "style", "track", "video", "worker", "xslt"]);
// For a client that says no destination. A page address may hold a dot, so only these endings count.
const FILE_PATH = /\.(js|mjs|cjs|css|map|json|wasm|webmanifest|png|jpe?g|gif|webp|avif|svg|ico|woff2?|ttf|otf|eot|mp3|mp4|webm|ogg|wav)$/i;

export function siteLabel(hostname, baseDomain) {
  const suffix = `.${baseDomain}`;
  if (!hostname.endsWith(suffix)) {
    return null;
  }
  const label = hostname.slice(0, -suffix.length);
  if (!SITE_LABEL.test(label) || label.includes("--")) {
    return null;
  }
  return label;
}

// previewLabel answers a preview's label in front of the base domain, or null.
export function previewLabel(hostname, baseDomain) {
  const suffix = `.${baseDomain}`;
  if (!hostname.endsWith(suffix)) {
    return null;
  }
  const label = hostname.slice(0, -suffix.length);
  if (!PREVIEW_LABEL.test(label) || label.split("--").length !== 2) {
    return null;
  }
  return label;
}

export default {
  async fetch(request, env) {
    const baseDomain = typeof env.BASE_DOMAIN === "string" ? env.BASE_DOMAIN.trim().toLowerCase() : "";
    if (!baseDomain || !env.SITES || !env.SITE_HOSTS) {
      console.error("sites router: BASE_DOMAIN, SITES or SITE_HOSTS is not bound");
      return plainError(503, "This site is temporarily unavailable.");
    }
    const url = new URL(request.url);
    const hostname = url.hostname;
    const key = hostKey(hostname, baseDomain);
    if (!key) {
      return notFound(env.ABUSE_URL);
    }
    const entry = await lookupEntry(env.SITE_HOSTS, key);
    if (!entry) {
      return notFound(env.ABUSE_URL);
    }
    // Only a host in the table is sent on: a custom domain is written there once its certificate is active.
    if (url.protocol === "http:" && !visitorIsOnHttps(request) && !url.pathname.startsWith(CERTIFICATE_CHECK_PATH)) {
      return httpsRedirect(url);
    }
    // Server code never runs with unfiltered egress (deploy.sh --outbound binds the filter).
    if (entry.limits && !env.OUTBOUND) {
      console.error(`sites router: ${hostname} is a server site but no outbound Worker is bound; refusing it`);
      return plainError(503, "This site is temporarily unavailable.");
    }
    if (entry.paused) {
      return pausedPage();
    }
    if (entry.limits && readsPrerenderedCache(request)) {
      return notFound(env.ABUSE_URL);
    }
    let response;
    try {
      response = await siteWorker(env, entry).fetch(forwardable(request));
    } catch (err) {
      if (String(err?.message).startsWith("Worker not found")) {
        return notFound(env.ABUSE_URL);
      }
      console.error(`sites router: ${hostname}: ${err?.stack ?? err}`);
      return plainError(502, "This site could not be reached.");
    }
    // A server site's code answers for itself; only a static site falls back to its start page.
    if (!entry.limits && isStartPageForMissingFile(request, response)) {
      await response.body?.cancel();
      response = plainError(404, "Not found.");
    }
    return withSiteHeaders(response, hostname, previewLabel(hostname, baseDomain) !== null, entry.limits !== undefined);
  },
};

// A customer's own proxy in front may fetch over http for a visitor on https: a redirect there never ends. Anyone
// can send these headers, and gains only the page over http for themselves, as before.
function visitorIsOnHttps(request) {
  const proto = request.headers.get("x-forwarded-proto")?.split(",")[0].trim().toLowerCase();
  return proto === "https" || /"scheme"\s*:\s*"https"/i.test(request.headers.get("cf-visitor") ?? "");
}

// 308 keeps the method and body, as for apps; the port goes, as https does not answer on an http one.
function httpsRedirect(url) {
  const target = new URL(url);
  target.protocol = "https:";
  target.port = "";
  return new Response(null, {
    status: 308,
    headers: { location: target.href, "cache-control": `private, max-age=${HTTPS_MEMORY_SECONDS}` },
  });
}

// A single-page site answers a file it does not have with its start page and 200: during a deploy a browser
// would take that for the script it asked for, and may keep it. No static file of these kinds is served as HTML.
function isStartPageForMissingFile(request, response) {
  if (response.status !== 200 || !response.headers.get("content-type")?.startsWith("text/html")) {
    return false;
  }
  const destination = request.headers.get("sec-fetch-dest");
  return destination === null ? fetchesFile(request) : FILE_DESTINATIONS.has(destination);
}

// Without a destination: a path that looks like a file, from a client that did not ask for a page. An address
// typed or followed says it takes HTML, whatever it ends in.
function fetchesFile(request) {
  const takesHtml = request.headers.get("accept")?.toLowerCase().includes("text/html") ?? false;
  return !takesHtml && FILE_PATH.test(new URL(request.url).pathname);
}

// OpenNext ships its pre-rendered pages as assets under this prefix; the site's own code reads them through
// the ASSETS binding, and no visitor should (EXC-661). Cloudflare reserves /cdn-cgi/ but that is not
// verified for a dispatch namespace, so the router refuses the prefix itself, in any spelling.
const PRERENDERED_CACHE = "/cdn-cgi/_next_cache";

function readsPrerenderedCache(request) {
  let path = new URL(request.url).pathname;
  for (let round = 0; round < 3; round++) {
    try {
      const decoded = decodeURIComponent(path);
      if (decoded === path) break;
      path = decoded;
    } catch {
      break;
    }
  }
  return path.toLowerCase().replace(/\/{2,}/g, "/").startsWith(PRERENDERED_CACHE);
}

// siteWorker is the site's user Worker; a server site runs under its plan's limits,
// and its outbound fetches carry the site's identity to the outbound Worker.
function siteWorker(env, entry) {
  if (!entry.limits) {
    return env.SITES.get(entry.script);
  }
  const outbound = { siteId: entry.script.slice("site-".length), projectId: entry.project };
  return env.SITES.get(entry.script, {}, { limits: entry.limits, outbound });
}

// hostKey is the SITE_HOSTS key for a request's host: <site>.<base domain>, or
// a custom hostname outside the base domain. Anything else under the base
// domain (the apex, nested names) has no site.
export function hostKey(hostname, baseDomain) {
  const label = siteLabel(hostname, baseDomain) ?? previewLabel(hostname, baseDomain);
  if (label) {
    return `${label}.${baseDomain}`;
  }
  if (hostname === baseDomain || hostname.endsWith(`.${baseDomain}`)) {
    return null;
  }
  return CUSTOM_HOSTNAME.test(hostname) ? hostname : null;
}

async function lookupEntry(table, hostname) {
  const value = await table.get(hostname, { cacheTtl: LOOKUP_CACHE_SECONDS });
  if (value === null) {
    return null;
  }
  const entry = hostEntry(value);
  if (!entry) {
    console.error(`sites router: ${hostname} maps to a value that is not a site entry; refusing it`);
  }
  return entry;
}

// hostEntry reads a SITE_HOSTS value: a plain script name is a static site; a
// JSON entry is a server site, refused whole unless every field is sound, so a
// bad entry never runs without its limits.
export function hostEntry(value) {
  if (!value.startsWith("{")) {
    return SITE_SCRIPT.test(value) ? { script: value } : null;
  }
  let parsed;
  try {
    parsed = JSON.parse(value);
  } catch {
    return null;
  }
  const { script, project, cpuMs, subRequests, paused = false } = parsed;
  const sound = typeof script === "string" && SITE_SCRIPT.test(script) &&
    typeof project === "string" && PROJECT_ID.test(project) &&
    withinLimit(cpuMs, MAX_CPU_MS) && withinLimit(subRequests, MAX_SUBREQUESTS) && typeof paused === "boolean";
  return sound ? { script, project, paused, limits: { cpuMs, subRequests } } : null;
}

function withinLimit(value, ceiling) {
  return Number.isInteger(value) && value >= 1 && value <= ceiling;
}

// forwardable drops the platform's own header namespace, so a visitor cannot
// pass a site off as another; everything else is the visitor's own request.
function forwardable(request) {
  const headers = new Headers();
  for (const [name, value] of request.headers) {
    if (!name.startsWith(INTERNAL_HEADER_PREFIX)) {
      headers.append(name, value);
    }
  }
  return new Request(request, { headers });
}

// A preview is kept out of search engines and never sends its unguessable
// hostname on as a referrer, whatever its own pages ask for.
function withSiteHeaders(response, hostname, preview, ranCode) {
  const headers = siteHeaders(response.headers, hostname, ranCode, preview);
  if (response.status === 101) {
    if (!response.webSocket) {
      return plainError(502, "This site could not be reached.");
    }
    // A handshake sets cookies like any answer; only its socket is carried over.
    return new Response(null, { status: 101, webSocket: response.webSocket, headers });
  }
  // Copied whole, so body encoding and other options the site set carry over.
  const result = new Response(response.body, response);
  for (const name of [...result.headers.keys()]) {
    result.headers.delete(name);
  }
  for (const [name, value] of headers) {
    result.headers.append(name, value);
  }
  return result;
}

// siteHeaders are the headers a site's answer may carry: never the platform's
// or Cloudflare's namespaces from code, never a cookie for another host.
export function siteHeaders(source, hostname, ranCode, preview = false) {
  const headers = new Headers(source);
  if (ranCode) {
    for (const name of [...headers.keys()]) {
      if (RESERVED_RESPONSE_PREFIXES.some((prefix) => name.startsWith(prefix))) {
        headers.delete(name);
      }
    }
  }
  headers.set("x-content-type-options", "nosniff");
  // This host alone, never its subdomains, whatever the site's code asks for. A browser ignores it over http.
  headers.set("strict-transport-security", `max-age=${HTTPS_MEMORY_SECONDS}`);
  if (preview) {
    headers.set("x-robots-tag", "noindex, nofollow");
    headers.set("referrer-policy", "no-referrer");
  } else if (!headers.has("referrer-policy")) {
    headers.set("referrer-policy", "strict-origin-when-cross-origin");
  }
  const cookies = headers.getSetCookie();
  if (cookies.length > 0) {
    headers.delete("set-cookie");
    for (const cookie of cookies.filter((cookie) => cookieStaysOnHost(cookie, hostname))) {
      headers.append("set-cookie", cookie);
    }
  }
  return headers;
}

// cookieStaysOnHost refuses a Domain attribute naming anything but the site's
// own host: until the user-content domain is on the Public Suffix List, a
// Domain=<base domain> cookie would reach every other site.
// This covers Set-Cookie only; a script's document.cookie is out of its reach, so
// the Public Suffix List entry is what closes it (check-psl.sh confirms it).
function cookieStaysOnHost(cookie, hostname) {
  for (const attribute of cookie.split(";").slice(1)) {
    const [name, ...rest] = attribute.split("=");
    if (name.trim().toLowerCase() === "domain") {
      const domain = rest.join("=").trim().toLowerCase().replace(/^\./, "");
      if (domain !== hostname) {
        return false;
      }
    }
  }
  return true;
}

function plainError(status, message) {
  return new Response(message, {
    status,
    headers: {
      "content-type": "text/plain; charset=utf-8",
      "cache-control": "no-store",
      "x-content-type-options": "nosniff",
    },
  });
}

// pausedPage answers a server site that used its month (EXC-661); its code does not run.
function pausedPage() {
  return new Response("This site is paused until its plan's monthly allowance renews.", {
    status: 503,
    headers: {
      "content-type": "text/plain; charset=utf-8",
      "cache-control": "no-store",
      "x-content-type-options": "nosniff",
    },
  });
}

function notFound(abuseUrl) {
  const report = safeAbuseUrl(abuseUrl);
  const reportLine = report
    ? `<p>Seeing something harmful on a site here? Please <a href="${escapeHtml(report)}">report abuse</a>.</p>`
    : "";
  const body = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Site not found</title>
<style>body{font-family:system-ui,sans-serif;max-width:32rem;margin:4rem auto;padding:0 1rem;color:#222;background:#fff}
@media (prefers-color-scheme:dark){body{color:#ddd;background:#111}a{color:#8ab4f8}}</style>
</head>
<body>
<h1>Site not found</h1>
<p>There is no site at this address.</p>
${reportLine}
</body>
</html>
`;
  return new Response(body, {
    status: 404,
    headers: {
      "content-type": "text/html; charset=utf-8",
      "cache-control": "no-store",
      "x-content-type-options": "nosniff",
      "referrer-policy": "no-referrer",
      "content-security-policy": "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'",
    },
  });
}

function safeAbuseUrl(value) {
  if (typeof value !== "string") {
    return null;
  }
  const trimmed = value.trim();
  return /^(https:\/\/|mailto:)\S+$/i.test(trimmed) ? trimmed : null;
}

function escapeHtml(text) {
  return text
    .replaceAll("&", "&amp;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;");
}
