# Rotating the token-signing key (EXC-17)

One ES256 key signs every end-user access token. It lives in the vault as a ring of up to three keys, and rotation never signs anyone out: refresh tokens are opaque database rows, not JWTs, so only access tokens (`ACCESS_TTL`, 3600 s in the chart) are affected, and clients refresh without the user noticing.

| Key | Signs | Published | Role |
|---|---|---|---|
| current | yes | yes | the key that signs |
| staged | no | yes | published ahead so every verifier knows it before it signs |
| previous | no | yes | verifies tokens signed before the promote; also derives auth's email-code key; never signs |

Every key carries a `kid`, the RFC 7638 thumbprint of its public key. Verifiers pick the key by `kid`, refetch the key set on an unknown `kid`, and try every key for an old token that has none.

## Routine rotation

All calls are `/api/admin/signing-key/...` on the Studio host (or the admin host in cloud), as a signed-in platform admin session. A narrowed token is refused.

1. `GET status`: current, staged and previous key ids and times, never key material.
2. `POST stage`: generates a key and publishes it. Refused unless every sampled answer of the auth service lists the current key id, which means auth runs the version that publishes thumbprint key ids.
3. Wait at least 30 minutes. This is longer than every verifier's cache (auth reload 60 s, functions gateway 30 s, engine 30 s, CDN 30 s).
4. `POST promote`: the staged key signs, the old one becomes previous. Refused inside the window, while a previous key may still have live tokens, or while auth does not publish the staged key id.
5. Wait `ACCESS_TTL` plus 5 minutes (the promote records `retire_after`).
6. `POST retire`: drops the previous key. Refused before `retire_after`.

Set the platform's `SIGNING_KEY_ACCESS_TTL_SECONDS` to auth's `ACCESS_TTL` (default 3600). On a single host both come from one `ACCESS_TOKEN_TTL_SECONDS` in `.env`. In the chart, `signingKey.accessTtlSeconds` feeds the platform, and the platform-aio chart must pass the same value to auth as `ACCESS_TTL`.

## Key compromise

`POST emergency` with `{"confirm":"expire-access-tokens"}` makes a new key current at once and drops every other. Every access token stops verifying; clients refresh with their refresh token. Verifiers drop the old key within auth's 60 s reload plus their own 30 s cache; if that is too slow, restart auth, then graphql and provisioning.

## Things to know

- Single host and Kubernetes behave the same. The route exists wherever `/api/admin` is served (self-hosted installs serve it on the Studio host). There is no Studio button or CLI wrapper yet.
- Roll back auth only after `retire`: an older auth publishes one key and cannot verify tokens signed by a promoted key.
- A vault backup older than the last promote restores an old ring; rotate again after a restore.
- Customers who verify tokens offline must pick the key by `kid` and refetch the JWKS on an unknown `kid`. The first deployed thumbprint `kid` replaces the old fixed `excalibase-auth-key`. `GET /api/vault/pki/public-key` returns the current key only.
