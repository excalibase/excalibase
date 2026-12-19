# High availability

For the Kubernetes install (`charts/platform-aio` in `excalibase-service`). A
single host (Docker or Podman) has no high availability.

**Every time on this page is a measurement on a 3-node staging cluster
(RKE2, 8 vCPU / 24 GB per node, December 2026), not on production and not on a
tagged release.** Most rows are one run. Expect your own numbers to differ.

## Outside object storage is required

Project database backups and their WAL archive, the platform database's
backups and customer files need an S3-compatible store **outside the
cluster**:

- Cloudflare R2, or
- your own MinIO or RustFS cluster of 4 or more servers.

AWS S3 can hold customer files and platform database backups, but not project
database backups: the platform issues each project a temporary credential for
its own prefix, which it can only do on R2 or through STS on MinIO and RustFS.

The bundled RustFS is one pod on one node's volume, for single-server and
trial installs. While its node is down there are no backups and no files, and
database failover is slower. The settings to use are in the chart's install
notes, which warn when an HA install still uses the bundled store, and in
[self-host.md](./self-host.md#object-storage-without-a-cloud-bucket-bundled-rustfs).

No failover with an outside store has been timed yet. The staging runs below
used the bundled RustFS.

## What the install needs

| Piece | Setting |
|---|---|
| 3 nodes | so the cluster's etcd keeps quorum without one |
| Platform database | `platformDb.instances: 3` |
| NATS (realtime, change capture) | `nats.replicas: 3` ([runbook](https://github.com/excalibase/excalibase-service/blob/main/charts/platform-aio/runbooks/nats-cluster.md) for an existing install); not yet timed on a node loss |
| Provisioning, 2 pods | `provisioning.persistence.enabled: false`. **`rke2/install-platform.sh` sets it to `true`**, which keeps one pod: sign-in and the API then wait for that pod's node |
| Project databases | a plan with 2 or more copies; a 1-copy database is down as long as its node |
| Cloudflare in front | nothing: `rke2/install-platform.sh` sees proxied public hosts and has the edge read the client address from `CF-Connecting-IP`. If you proxy the records after installing, run it again. `EDGE_CLOUDFLARE=true` or `false` overrides |

## Losing one server

One node stopped for 300 s; the figure is the longest outage seen, in seconds.
Provisioning ran with `persistence.enabled=false`, NATS as one server.

| Service | Outage (staging) |
|---|---|
| Studio pages | 0 |
| Sign-in, project list, API | 64 and 101 (the platform database failing over) |
| Storage link signing | 68 and 101 |
| App with 2 copies | 0 to 3 |
| App with 1 copy | 83; 365 if it was last deployed before the upgrade (redeploy it) |
| Sign-in service for your apps' users | 0 |
| GraphQL / REST, database not on the lost node | 1 to 16 |
| GraphQL / REST / database port, 1-copy database on the lost node | 356 to 359: the whole outage |
| Function call, runtime not on the lost node | 53 |
| Function call, runtime on the lost node | 358 to 377, for a runtime created before the upgrade (redeploying the function does not update it); a newer runtime is unmeasured |
| Certificate issuance | 0 to 72 |
| Database operator webhook | 0 |

These stay down for the whole outage:

| Single point | Outage (staging) |
|---|---|
| Web names, database ports or SSH bastion whose one IP address is on the lost node | 333 to 382 |
| Logs (Loki, one pod on a node volume) | 356 |
| NATS run as one server | 281 |
| Bundled RustFS | 293 to 303 |

Losing two of three nodes has not been measured.

## Database failover: about 50 s

For a project database with 2 copies whose primary node reboots, the best
write outage measured is **49.4 s** (49.8 s in an earlier run). It is mostly
CloudNativePG's own safety steps:

| Step | Time (staging) |
|---|---|
| Notice the primary is gone | 16 to 22 s |
| Operator picks the new primary | about 4 to 11 s |
| **Primary lease**: the replica waits to take over the lease (15 s by default) | about 16 s |
| **WAL receiver**: the replica waits for the stream from the old primary to end | 6 to 14 s |
| **Archive check**: before promoting, the replica asks the WAL archive for anything the old primary archived but never streamed | 13 to 22 s; the longer one with the archive on the lost node |
| Point the read-write address at the new primary | 2 to 4 s |

The step times come from different runs, so they do not add up to one total.
The lease, receiver and archive times were read from the logs of runs that took
67 s and 95 s; the runs near 50 s were not broken down that far.

Slower results seen on the same cluster:

| Case | Write outage (staging) |
|---|---|
| Bundled RustFS on the lost primary's node, node came back | 73.8 s |
| Same, node did not come back | 110.8 s |

Shortening the primary lease is possible in CloudNativePG
(`spec.primaryLease`) but has not been tested here, and a shorter lease also
makes an isolated primary stop sooner during short Kubernetes API
interruptions.
