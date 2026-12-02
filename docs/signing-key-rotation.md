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
2. `POST stage`: generates a key and publishes it. Refused unless EVERY auth pod lists the current key id: the platform resolves `AUTH_INTERNAL_URL` to every pod address and asks each on its own connection, so on Kubernetes point it at a headless Service (a plain ClusterIP resolves to one address and checks only one pod). `status` lists what each pod serves under `authPods`.
3. Wait at least 30 minutes. This is longer than every verifier's cache (auth reload 60 s, functions gateway 30 s, engine 30 s, CDN 30 s).
4. `POST promote`: the staged key signs, the old one becomes previous. Refused inside the window, while a previous key may still have live tokens, or while auth does not publish the staged key id.
5. Wait `ACCESS_TTL` plus 5 minutes (the promote records `retire_after`).
6. `POST retire`: drops the previous key. Refused before `retire_after`.

Set the platform's `SIGNING_KEY_ACCESS_TTL_SECONDS` to auth's `ACCESS_TTL` (default 3600). On a single host both come from one `ACCESS_TOKEN_TTL_SECONDS` in `.env`. In the chart, `signingKey.accessTtlSeconds` feeds the platform, and the platform-aio chart must pass the same value to auth as `ACCESS_TTL`.

## Key compromise

`POST emergency` with `{"confirm":"expire-access-tokens"}` makes a new key current at once and drops every other. Every access token stops verifying; clients refresh with their refresh token. The platform then publishes `signing-keys.changed` on NATS and every auth pod reloads within about a second.

Worst cases, from the moment `emergency` returns:

| Verifier | Signal received | Signal lost (NATS down) | Cut off from its source |
|---|---|---|---|
| auth pod (verify and sign) | about 1 s | 72 s (60 s timer plus up to 12 s jitter) | refuses everything 5 min after its last good reload |
| engine | about 31 s (auth already reloaded, plus its 30 s JWKS cache) | about 102 s (72 s plus 30 s) | refuses everything 5 min after its last good fetch |
| functions gateway (reads the vault) | at most 30 s (its cache) | same, it does not use the signal | refuses everything 5 min after its last good read |
| customer backend using the JWKS | at most 30 s after auth reloads (`Cache-Control: max-age=30`), longer only if it caches against that header | 102 s | not ours to bound |

So an emergency is closed everywhere in about 35 s normally and in about 105 s when the bus is down, and any component that cannot refresh at all stops trusting its keys after 5 minutes. An auth pod that is stale also answers 503 on the JWKS. Restarting auth, graphql and provisioning remains the fallback if a pod is not recovering.

`status` shows `authPods`: the key ids each pod serves, so you can see when every pod is on the new key.

If a promote or an emergency answers that the legacy leaves were not updated, the ring is already written and every key is published; repair the old leaves with `POST /api/admin/signing-key/mirror-legacy` (for example `curl -X POST -H "Cookie: ..." https://STUDIO_HOST/api/admin/signing-key/mirror-legacy`). The two legacy leaves are written together: if the second write fails the first is put back, so they never hold halves of two keys.

Every call, refused ones included, is written to the admin audit log as `signing_key.<op>` with the outcome.

## Things to know

- Single host and Kubernetes behave the same. The route exists wherever `/api/admin` is served (self-hosted installs serve it on the Studio host). The Studio page and a CLI wrapper are the next EXC-17 PR.
- Roll back auth only after `retire`: an older auth publishes one key and cannot verify tokens signed by a promoted key.
- A vault backup older than the last promote restores an old ring; rotate again after a restore.
- Customers who verify tokens offline must pick the key by `kid` and refetch the JWKS on an unknown `kid`. The first deployed thumbprint `kid` replaces the old fixed `excalibase-auth-key`. `GET /api/vault/pki/public-key` returns the current key only.
