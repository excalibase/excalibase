// A call's claims are read here, on the main thread, where none of a function's
// code runs, and handed to its worker as data.

const VERIFIED_HEADERS = ["X-Excalibase-Auth-Verified", "x-excalibase-auth-verified"];
const AUTH_HEADERS = ["Authorization", "authorization"];

function firstOwn(headers: Record<string, string>, names: string[]): string | undefined {
  const name = names.find((n) => Object.hasOwn(headers, n) && headers[n]);
  return name === undefined ? undefined : headers[name];
}

// base64url JWT payload. The gateway has verified the signature already.
function decodeClaims(authorization: string): Record<string, unknown> | null {
  if (!authorization.toLowerCase().startsWith("bearer ")) return null;
  const parts = authorization.slice(7).trim().split(".");
  if (parts.length !== 3) return null;
  try {
    const base64 = parts[1].replaceAll("-", "+").replaceAll("_", "/");
    const claims: unknown = JSON.parse(atob(base64.padEnd(Math.ceil(base64.length / 4) * 4, "=")));
    return claims !== null && typeof claims === "object" && !Array.isArray(claims)
      ? claims as Record<string, unknown>
      : null;
  } catch (_) {
    return null;
  }
}

/**
 * The claims of a token the gateway verified (EXC-518), or null. The gateway
 * sets X-Excalibase-Auth-Verified: 1 after checking signature and project, and
 * drops a marker the caller sent.
 */
export function verifiedClaims(headers: Record<string, string> | undefined): Record<string, unknown> | null {
  if (!headers || firstOwn(headers, VERIFIED_HEADERS) !== "1") return null;
  const authorization = firstOwn(headers, AUTH_HEADERS);
  return typeof authorization === "string" ? decodeClaims(authorization) : null;
}
