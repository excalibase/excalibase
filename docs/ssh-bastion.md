# SSH bastion (EXC-966)

The SSH bastion (`server-go/cmd/sshbastion`) lets customers reach their
database through `ssh -L` with a key they added in Studio. It does public-key
login and `direct-tcpip` forwards only: no shell, no exec, no reverse forward.
It sits behind the `sshbastion` feature flag; with the flag off the control
plane does not serve the bastion's routes, so the bastion cannot fetch its host
key and does not start.

The bastion has no database, vault or Kubernetes credentials. Everything comes
from the control plane, with one service token for the `svc-ssh-bastion`
principal.

## Settings

| Variable | Required | Default | Meaning |
|---|---|---|---|
| `PROVISIONING_URL` | yes | | The control plane's in-cluster listener, `http(s)://host:port`. No credentials in the URL. |
| `SSH_BASTION_TOKEN_FILE` | one of the two | | File holding the `svc-ssh-bastion` token. Read on every call, so a rotated token is picked up without a restart. Up to 4 KiB, one line. |
| `SSH_BASTION_TOKEN` | one of the two | | The token itself, when no file is mounted. The file wins when both are set. |
| `SSH_BASTION_SERVICE_CIDRS` | yes | | The cluster's Service range, comma separated, one per IP family. A granted address must resolve inside it. |
| `SSH_BASTION_LISTEN_ADDR` | no | `:2222` | Where SSH is served. |
| `SSH_BASTION_KEY_PULL_SECONDS` | no | `10` | How often the key list is pulled. |
| `SSH_BASTION_KEY_MAX_STALE_SECONDS` | no | `120` | How long the key list is trusted after the last good pull. Must be longer than the pull interval. |
| `SSH_BASTION_RECHECK_SECONDS` | no | `30` | How often live tunnels are rechecked. |
| `SSH_BASTION_RECHECK_MAX_MISSED` | no | `3` | Failed rechecks in a row after which every tunnel is closed. |
| `SSH_BASTION_NODE_CIDRS` | no | | The cluster's node addresses, comma separated. When 20 or more connections in 5 minutes all come from them or from internal ranges, and none from anywhere else, the client address is being lost and readiness fails. A node or internal connection that sends nothing (a TCP probe) is not counted. |
| `SSH_BASTION_HEALTH_ADDR` | no | | Where `/healthz` and `/readyz` are served. Unset serves neither. |

Timings are whole numbers from 1 to 86400 (the missed count: 1 to 100). Any
other value stops the bastion at start.

## What Studio is told

The control plane (not the bastion) reads these two, and Studio shows them with
the fingerprint of the stored host key:

| Variable | Meaning |
|---|---|
| `SSH_BASTION_PUBLIC_HOST` | Host name or address customers reach the bastion at. |
| `SSH_BASTION_PUBLIC_PORT` | Its public port. |

With either unset (or not a plain host and port) Studio says SSH is not set up
and shows no command.

## The token's capabilities

The token must hold exactly these, and only the `svc-ssh-bastion` principal
can hold them:

- `sshbastion:authorize`, `sshbastion:recheck`, `sshbastion:report`
- `sshbastion:keys:read`, `sshbastion:denylist:read`
- `vault:read:ssh-bastion/host-key`

## What it calls

| When | Call | On any failure |
|---|---|---|
| Start | `GET /api/vault/secrets/ssh-bastion/host-key` | The bastion does not start. The key must be Ed25519 and match the stored public key and fingerprint. |
| Every pull interval | `GET /internal/ssh/keys?after=<cursor>` | Nothing changes. After the max staleness with no good pull, every login is refused and an error is logged on each failed pull until one succeeds. |
| Every 10 s, a snapshot every 5 min | `GET /internal/ssh/denylist?after=<cursor>` | Nothing changes; the copy keeps the bans it has. A page with an entry missing its network or expiry is refused whole. A network that does not parse or is not masked is skipped, counted and logged, and the rest of the page applies. |
| Each channel open | `POST /internal/ssh/authorize` | The open is refused. Nothing is cached between opens. A key one replica suspended for churn is refused here by every replica. |
| Every recheck interval | `POST /internal/ssh/recheck` (at most 4096 ids per call) | A missed recheck. The tunnels it names are closed; after the max missed rechecks in a row every tunnel is closed. No tunnel outlives 12 hours, control plane or not. |
| Every 5 s | `POST /internal/ssh/report` (closes) | The closes are counted as failed and not retried; the control plane's recheck and sweeper close rows a lost report leaves open. |
| Every 5 s | `POST /internal/ssh/report` (events: failed logins, churn suspensions) | The events are counted as failed. A churn suspension is sent again on the next flush until it is delivered or would have ended; failed logins are not. |

A failure is any of: no usable token, a transport error or timeout, a status
other than 200 (redirects are not followed), a body over the call's bound, a
body that is not exactly one JSON value, or an answer missing a field the call
needs or carrying a malformed id, fingerprint or cursor. The token never
appears in a log or an error.

A deleted account's keys are revoked in place, so the revoke reaches the bastion on its next pull. The
revoked row is deleted 72 hours later (three times the longest staleness the bastion accepts), which also removes
the key's name, public key and last address with the account. A bastion that was cut off from the
control plane for longer than that may never see such a revoke; the retention is the limit of that guarantee.

The key list is kept by key id, not fingerprint, so a key that was revoked and
added again (a new id) never loses to the old id's tombstone. A fingerprint
that two active ids share is refused until a pull settles it. A snapshot
replaces the whole list. Expired keys are refused at login even before the
next pull.

## Network

With the flag on, provisioning fences every project namespace for the bastion
(pods labelled `app=ssh-bastion` in the platform namespace):

- `database-postgres-from-ssh-bastion` admits them to CNPG instance pods on 5432
  and 10260 (the DocumentDB gateway);
- `database-mysql-from-ssh-bastion` admits them to MOCO's mysqld pods on 3306;
- `namespace-isolation` keeps admitting the rest of the platform namespace, but
  not the bastion's pods, so the bastion reaches no other pod or port there.

App pods are never selected. Namespaces made before the flag was turned on are
narrowed by the boot backfill (allows first, then the isolation policy); a
namespace with no isolation policy is left alone. With the flag off nothing
changes. Turning it off later leaves those policies in place: with no bastion
running they admit no pod, and they admit less than the flag-off fence does.
The bastion's own egress policy (the chart) is the second layer.

## Known gaps

- The control plane's internal listener is plain HTTP, so the host key and the
  token cross the cluster network unencrypted. The plan calls for TLS on this
  path; until then, network policy is what keeps other pods off it.
- There is no push to live tunnels yet: the control plane serves the
  `/internal/ssh/events` long-poll, but the bastion does not call it. A revoke,
  role drop, suspension or switch-off reaches a live tunnel at the next recheck,
  within `SSH_BASTION_RECHECK_SECONDS`.
