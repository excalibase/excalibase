# EXC-994: warm Postgres pods for serverless databases

Step 2 of serverless databases (epic EXC-992). Written 2026-12-12.

Sources:
- CloudNativePG `v1.30.1` (commit 2a35abb), the version our charts pin. Line numbers below are from that tag.
- The EXC-986 study (knowledge repo `plans/EXC-986-serverless-cnpg.md`), its warm-pod spike and its network-disk spike.
- A k3d proof for this design (k3s v1.35.0, CNPG 1.30.1, `postgresql:18.6-system-trixie`), run 2026-12-12. The cluster was deleted afterwards.
- Prod, read only: one server (32 CPU, 64 GB, kubelet `maxPods` 200, Kubernetes v1.35.8+rke2r1). Tenant volumes are `local.csi.openebs.io`, pinned with the `openebs.io/nodename` node-affinity key. The node's `/` is a shared mount.

## Short answer

- **The warm pod is the database's own CNPG instance pod, kept fenced.** CNPG's fencing (`cnpg.io/fencedInstances`) stops Postgres and leaves the pod, the instance manager and the mounted disk in place. A wake removes the fence, and the instance manager starts Postgres with CNPG's own configuration. CNPG owns the pod the whole time, so failover, backups and WAL archiving stay CNPG's.
- **A shared pool of generic pods cannot be a CNPG instance.** A CNPG instance pod's identity is fixed when the pod is created, and Kubernetes does not let those fields change. So "pre-start a pod, then decide which database it serves" is impossible with upstream CNPG. It is also impossible in our layout, because each project has its own namespace. Details below.
- **The disk is never "attached late" on local storage.** Kubernetes mounts the claim when CNPG creates the pod, and it stays mounted while the pod is fenced. The local-disk `Attacher` therefore moves nothing. It proves, at the moment it reads, that the disk is on the target's server and mounted in the target pod and in no other pod; a wake runs it again right before lifting the fence. A network disk (EXC-997) implements the same interface and does real work there.
- **Capacity.** While fenced, the pod is shrunk in place to a small size: 20m CPU and 128 MiB in the proof. On a wake it grows back to its sold size *before* the fence lifts. Each server keeps free room for that growth, so an awake database always holds its full sold CPU and RAM.
- **Measured wake** (k3d, from the moment the fence is lifted to the first `INSERT` on the pod's address):
  - at full size: median **275 ms** (227-565 ms, 7 runs);
  - with the grow step included: median **467 ms** (290-805 ms, 7 runs).

  For comparison, CNPG's cold path takes 12.5 s by default and 4.1 s with 1 s probes (EXC-986). The grow time includes `kubectl` polling for the allocated size.
- **Never two pods on one disk.** Kubernetes does *not* prevent it: in the proof, a second pod mounted the fenced database's ReadWriteOnce claim and read `PG_VERSION`. Three things guard against it: a lease whose fencing token is stamped on the Cluster and pod, so Kubernetes refuses a stale holder's write, the `Attacher`'s live check of which pods mount the claim, and ReadWriteOncePod for new serverless claims (recommended; prod's OpenEBS driver already serves 4 RWOP volumes).

## The question: how does CNPG keep owning a pre-started pod?

### Why a generic warm pod cannot become a database's CNPG instance

A CNPG instance pod is bound to one Cluster when it is created. Each of the following is set at creation and cannot change on a running pod:

| What | Where (CNPG 1.30.1) | Why it matters |
|---|---|---|
| `POD_NAME`, `NAMESPACE` and `CLUSTER_NAME` env vars | `pkg/specs/pods.go:136,140,144` | The instance manager reads which Cluster it serves from these. Kubernetes rejects env changes on a running pod. |
| `serviceAccountName` (the Cluster's own account) | `pkg/specs/pods.go:202` | Its RBAC reaches only this Cluster's Secrets and objects. Kubernetes cannot change it on a running pod either. |
| The instance manager's cache watches one Cluster by name, in one namespace | `internal/cmd/manager/instance/run/cmd.go:183-188` | A started manager cannot switch to another Cluster. |
| Pod name `<cluster>-<serial>`, and a pgdata volume on the claim of the same name | `pkg/specs/pods.go:540-575` | Pod names are immutable. |
| The pod belongs to the Cluster through its controller ownerReference, in the Cluster's namespace | `internal/controller/cluster_controller.go:1402-1410, 1535-1550`; `cluster_status.go:166-181` | ownerReferences do not cross namespaces, and each project has its own namespace (`server-go/internal/provisioner/postgresql.go`, "database pods in <namespace>"). |

So a pool of pre-started pods shared by many databases cannot run the CNPG instance manager for whichever database wakes. Xata gets around this with a fork (`bootstrap.noop`, `storage.mountPropagation`) and by handing out whole pre-made Clusters. That moves each database to a new Cluster name, with new Services, Secrets and backup path, on every wake. Our database identity is its Cluster name in its project namespace, so that would mean a fork plus an identity rewrite. We do not take that path.

### Options weighed

| Option | Verdict | Evidence |
|---|---|---|
| **A. The warm pod is the database's own CNPG instance pod, pre-created and fenced. The disk is mounted at creation; on local storage nothing is attached late.** | **Chosen.** | Below. |
| A'. The same pod, but its pgdata volume replaced by a placeholder through `cnpg.io/podPatch` (`pods.go:578`), with the real disk bind-mounted onto it on wake (the spike's mount). | Rejected. | Once the pod is Ready, `checkHasMissingPVCs` (`internal/controller/cluster_upgrade.go:431-436, 597-605`) sees that the Cluster's claim is not mounted and rolls the pod: CNPG deletes it. This check runs before the `reconcilePodSpec: disabled` escape hatch (`:443-447`). The instance manager also writes into PGDATA before it reaches the fence check: `pg_ident.conf` (`run/lifecycle/run.go:62` → `pkg/management/postgres/instance.go:425-437`), then config and certificates in the first reconcile (`internal/management/controller/instance_controller.go:197-216`). Those files would land on the placeholder and be hidden by the mount. |
| B. Hibernate, pre-create the pod ourselves, then let CNPG adopt it. | Rejected. | While `cnpg.io/hibernation=on`, any pod the Cluster owns moves the condition to `DeletingPods` (`pkg/reconciler/hibernation/status.go:116-136`), and the operator deletes it (`reconciler.go:66-100`). A pod without the ownerReference is not an instance at all (`cluster_controller.go:1402-1410`). When hibernation is turned off, CNPG creates its own `<cluster>-1`, and that create collides with a pre-made pod of the same name; nothing adopts the pre-made pod. How CNPG reports the collision is unverified. |
| C. A generic warm pod (the spike's agent) serves the database, and CNPG stays hibernated. | Rejected. | CNPG does not know the database is up. WAL is not archived: the spike ran `archive_mode=off` because the archive command needs CNPG's manager and the Cluster's account. TLS, metrics and the `-rw` Service all miss it. |
| D. Fork CNPG and pool whole Clusters (Xata). | Not now. | Fork maintenance, plus a namespace and identity rewrite on every wake, as above. Revisit only if A's per-database pod count becomes the limit. |

### Why A keeps CNPG correct (verified in source and in the proof)

- **Ownership.** The pod is created by CNPG, on the Cluster's own claim, with the Cluster's account. We change only three things: a Cluster annotation (`cnpg.io/fencedInstances`, `pkg/utils/fencing.go:52-180`), the pod's resources through the `resize` subresource, and `cnpg.io/hibernation` when the pod goes cold.
- **Fenced means stopped, and the pod stays up.**
  - The instance reconciler sees the fence and asks the lifecycle to stop Postgres (`instance_controller.go:506-527`).
  - The lifecycle will not start a fenced instance (`run/lifecycle/run.go:86-91`).
  - A pod created while the Cluster is fenced starts fenced: `initialize` reads the annotation (`instance_controller.go:554`).
  - Fencing also marks the instance as "might be unavailable" (`pkg/management/postgres/instance.go:300-305`). The startup probe then answers "Skipped" with 200 (`pkg/management/postgres/webserver/remote.go:287-297`), so the kubelet does not restart the pod. Readiness fails (`remote.go:310-317`), so the pod leaves the Service endpoints.
  - Proof: fenced for 60 s, the pod stayed Running, not Ready, with 0 restarts. The Cluster read `phase=Cluster in healthy state`, `currentPrimary=fdb-1`, with `readyInstances` empty.
- **Wake = lift the fence.** `RequestAndWaitFencingOff` restarts the postmaster through the normal lifecycle (`instance.go:1539-1569`). It uses CNPG's `custom.conf`, so archiving, TLS and the log pipes are all CNPG's.
  - Proof, run 1, after 14 fence cycles: `archive_mode=on`, `archive_command=/controller/manager wal-archive ...`, `ssl=on`. The pod's UID was unchanged and it had 0 restarts, so no rollout.
  - Proof, run 2, one full warm cycle (fence, shrink, grow, unfence):
    - The row written before the sleep was still there.
    - `pg_switch_wal()` moved `pg_stat_archiver` from `archived=1` to `archived=3`, `failed=0`, through CNPG's archive command.
    - Same pod UID; the Cluster read `readyInstances=1`, `currentPrimary=fdb-1`.
- **Failover.** CNPG never promotes a fenced instance (`internal/controller/replicas.go:104-108, 396-399`). A Free database has one instance, so there is nothing to fail over to anyway. For paid multi-copy databases, fence every instance, so that no replica is promoted while the primary sleeps.
- **Backups.** A fenced instance has no running Postgres, so a scheduled backup would fail, exactly as on a hibernated Cluster. The ScheduledBackup is suspended while warm, as `Pause` already does for hibernation (EXC-758). On wake it is resumed only after Postgres serves, the same order as `Resume`.
- **Resources are changed in place, invisibly to CNPG.**
  - CNPG decides a rollout by comparing the pod-spec *annotation* it stored at creation against the spec computed from the Cluster (`cluster_upgrade.go:698-735`). It never compares the pod's live resources.
  - It also skips the rollout check entirely while a pod is not Ready (`cluster_upgrade.go:324`).
  - The Cluster's `spec.resources` keeps the sold size, so every pod CNPG creates starts at full size.
  - Proof: in 7 cycles the pod was shrunk to 20m / 128 MiB, then grown to 500m / 512 MiB with `kubectl patch --subresource resize`, and the pod UID did not change.

### Costs and risks of A

1. **One pod per warm database.** A warm database uses a pod slot (prod: 200 per server) and its shrunk request. The pool is therefore bounded per server, and the least recently active sleepers stay cold (hibernated) and wake by the 4 s path. The planner below decides the split.
2. **The idle instance manager is not free.** It is a controller-runtime manager that watches its Cluster.
   - A fenced pod's cgroup held **41 MB** (`memory.current`, page cache included), inside the 128 MiB warm limit.
   - The spike's bare agent idled at 7 MB. That gap is what upstream CNPG costs.
3. **Re-sleeping right after a wake is slow.** `RequestAndWaitFencingOff` sleeps `2 × ReadinessProbePeriod` = 20 s inside the reconcile (`instance.go:1565`, `pods.go:94`), so a fence set within ~20 s of a wake waits for it. Measured: 21.8-23.7 s to stop Postgres in that case, against 0.76 s for the first fence. This does not slow a wake. Idle detection waits minutes before sleeping a database anyway.
4. **Resize is a moving part.**
   - It needs in-place pod resize. Kubernetes 1.35 has it: it worked in k3s v1.35.0 and prod runs v1.35.8.
   - The memory shrink worked while Postgres was stopped. A shrink below the instance manager's own use would OOM-kill it, so the warm size has to stay above that use (128 MiB held).
   - If the kubelet cannot grow the pod on wake, the resize stays pending. The wake then must **not** lift the fence. It falls back to cooling the database and waking it cold, or it waits. Lifting the fence on a pod still at 128 MiB would oversell.
5. **Readiness still gates Services.** The measured wake reaches the pod's own address. Through the `-rw` Service or the public LoadBalancer, the pod must also pass a readiness tick (1 s with EXC-993) plus endpoint propagation (~1-2 s on k3s, Cilium unmeasured). The waker (EXC-995) should dial the pod address it reads from the Cluster status.
6. **Platform health checks.** A fenced Cluster reports `readyInstances` 0 while its phase stays healthy. Anything that alarms on "not ready" must treat a warm database as asleep. That is the same rule as hibernation (`clusterHibernated` in `postgresql.go`), but keyed on the fence annotation.

## Never two pods on one disk

The proof shows Kubernetes allows it: a second pod mounted `fdb-1`'s ReadWriteOnce claim on the same node while CNPG's pod held it. ReadWriteOnce means one *node*, not one pod. So the rule is enforced in three layers:

1. **Lease with a fencing token (this PR).**
   - Table `warm_disk_leases` (migration 000190): `disk` = `<namespace>/<claim>`, `holder`, `token`, `expires_at`.
   - One SQL statement grants a lease only when none is live. Each grant gets `token + 1`, and the row is kept after release, so a token is never reused.
   - A check in the table alone is check-then-act: a holder can pass `Guard`, stall, and write after its lease lapsed and another holder took the disk. So the token is also stored on the objects themselves, and Kubernetes refuses the stale write:
     - Every write to the Cluster or the pod goes through `warmpool.Writer`. It reads the object, refuses when the object's `excalibase.io/warm-lease-token` annotation is higher than its own token, stamps its own token in the same update, and sends the `resourceVersion` it read. A write that loses the race conflicts, and the re-read sees the newer token.
     - A resize stamps the pod first, then sends the resize with the `resourceVersion` the stamp returned. A wake stamps the pod before it lifts the fence, so a stale holder's later shrink of that pod is refused.
     - CNPG recreates a pod without our annotation (a cool then a warm, a roll, a drain), so a pod's missing token cannot mean "no one". Before any pod write the Writer reads the pod's Cluster (its `cnpg.io/cluster` label) and refuses when the Cluster's token is higher than its own; when the Cluster does not carry its token yet, it stamps it there first. Every holder therefore writes the Cluster before its first pod write, and a stale holder meets the later token on the Cluster even on a pod nobody has stamped. A pod that names no Cluster is not written.
     - A holder can write only the Cluster (a user's pause). Reading the Cluster before a pod write is not atomic with the write, so a Cluster change alone would leave the stale holder's pod write standing. Every Cluster change therefore runs in three steps: claim the Cluster (stamp the token), stamp each of its pods, then write the change. A stale holder that read the Cluster before the claim read the pod before the stamp, so its pod write conflicts and its re-read sees the later token. A pod created after the claim meets the token on the Cluster. Once a Cluster change lands, no stale pod write can. A failed claim or stamp leaves the Cluster unchanged, so its error is honest. A pod deleted between the list and the stamp is skipped.
     - A user's pause or resume of a database the pool has written (its Cluster carries a token) takes the disk's lease and flips hibernation through the Writer (`warmpool.Hibernation`, given to the Postgres provisioner only while the flag is on). With the flag off, `Pause` and `Resume` run exactly as before. While the pool holds the disk, the pause or resume is refused with `ErrWarmDiskLeased` and can be tried again. A flip that landed is reported as landed even if releasing the lease then fails: the lease lapses on its own, and a reported failure would make `Pause` hand the nightly backup back to a hibernated database. Only a failed flip carries the release error with it.
     - `Guard` returns the lease's time left less a 2 s margin, counted from before its check was sent, so a slow check cannot push the budget past the lease. Each write is sent under a context deadline of that budget. The deadline only bounds when a write is *sent*: one the API server already accepted is not undone by the cancel. It keeps a stale write rare; the token refuses it.
     - What the token cannot cover: a Cluster that is deleted and created again (an in-place restore) starts with no token, and its first writer is then trusted on `Guard` and the deadline alone.
   - A stalled holder also fails `Guard`, `Renew` and `Release` once someone else holds the disk.
   - Lease times come from the database's clock only.
2. **Live check in the `Attacher` (this PR).** Before a wake, `LocalDisk.Attach` refuses in three cases:
   - the disk's volume is pinned to another server (`ErrWrongNode`);
   - any other pod that has not finished mounts the claim, Terminating ones included (`ErrDiskInUse`);
   - the target pod does not mount it (`ErrNotMounted`).
   The server comes from the volume's node affinity (`openebs.io/nodename` in prod, or `kubernetes.io/hostname`). An unpinned, unbound or ambiguous volume is refused, never guessed.
   The check holds only at the moment it reads: a pod could mount the claim during the grow that follows. So a wake runs `Attach` again right before it lifts the fence, and layer 3 closes the window on new claims.
3. **ReadWriteOncePod for new serverless claims (PR B).** With RWOP, the scheduler itself refuses a second pod on the claim. Prod's `local.csi.openebs.io` already serves 4 RWOP volumes. CNPG sets it through `spec.storage.pvcTemplate.accessModes`. Existing claims cannot change mode, so layers 1 and 2 stay.

Fencing tests:
- `internal/storage/postgres/pg_warm_disk_leases_test.go` (integration, real Postgres):
  - one holder at a time;
  - 16 concurrent acquirers, one winner;
  - a lapsed holder fenced off from check, renew and release after a new grant, and its old token dead even under the new holder's name;
  - tokens keep rising after a release;
  - `Fence.Guard` over the real store;
  - the check returns the lease's time left.
- `internal/warmpool/writer_test.go`, over fakes that enforce `resourceVersion` like the API server: a later holder's token on the Cluster or the pod refuses the write; a recreated pod with no token is refused when a later holder claimed its Cluster; the Cluster is claimed before the first pod write; a pod naming no Cluster is refused; a later holder writing between our read and our write makes ours conflict and then refuse; an ordinary conflict is retried; the write's deadline is the lease budget; a lost lease stops before reading.
- `internal/warmpool/writer_race_test.go`: a stale resize racing a later holder that writes only the Cluster is refused, on a stamped pod and on a recreated one, both at a fixed interleaving and over 300 concurrent rounds; a stale holder that starts during a later Cluster write is refused; pods are stamped before the Cluster change; a failed stamp leaves the Cluster unchanged; a deleted pod is skipped.
- `internal/warmpool/fence_test.go`: the check's round trip comes off the budget, and a check slower than the time left refuses.
- `internal/warmpool/hibernation_test.go` and `internal/provisioner/warm_pool_gate_test.go`: a pause or resume of a pooled database takes the primary's disk lease and writes through the Writer, is refused while the pool holds the disk, a landed flip stays landed when only the release fails, and an unpooled database is flipped as before.
- `internal/warmpool/attacher_test.go`: a second pod on the disk, only another pod on it, wrong server, target not mounting it, a lost lease (stops before reading anything).
- Each guarding branch was mutation-checked: broken once to confirm a test went red, then restored.

## Sizing the pool: awake databases keep their full size

`warmpool.PlanNode` decides, per server, which sleepers stay or become warm and which warm ones go cold:

- It starts from the server's allocatable, minus the admission headroom, minus every request *except* the pool's own warm pods. That is what awake databases and everything else leave free. Awake databases are never planned away. If they fill the server, every warm pod is cooled.
- Candidates go most recently active first, with ties broken by disk. A candidate is accepted only if the whole plan with it still fits:
  - the shrunk size of every warm pod;
  - the creation of every pod still to be made, added up, at its full sold size: CNPG creates them together, at the Cluster's size, and each shrinks only once fenced;
  - room for `WakeSlots` wakes at once. A warm database grows by its growth. A database left cold, or cooled, needs its full sold size, and it can wake only on this server;
  - and a free pod slot after `ReservePods`.
- A database turned away later can need more room to wake than the ones already accepted left. So after the pass, the least recently active warm ones are cooled until the whole plan fits.
- A database wakes only on the server holding its disk (owner, 12-12), so the plan is per server.

The wake itself must also hold the "full size" rule: grow, wait until the kubelet reports the allocated resources at the sold size, and only then lift the fence (risk 4).

## Wake and sleep sequences (PR B)

Each step below runs under the disk's lease, and every write goes through `warmpool.Writer` (token on the object, `resourceVersion` precondition, deadline from the lease).

- **Sleep, warm** (idle trigger): suspend the ScheduledBackup → stop the watcher (EXC-363) → set the fence → wait until Postgres is down → shrink in place.
- **Sleep, cold** (planner says no slot): as today's `Pause` (hibernation on). The fence annotation may stay, so a later warm start comes up fenced.
- **Cold → warm** (planner): set the fence, then hibernation off. CNPG creates the pod at full size, and it starts fenced (`instance_controller.go:554`). Shrink once it is Running.
- **Wake from warm:** `Attacher.Attach` → grow to the sold size → wait until it is allocated → `Attacher.Attach` again and stamp the pod → lift the fence → wait for Postgres on the pod address → resume the ScheduledBackup → restart the watcher.
- **Wake from cold:** today's `Resume`, with fast probes (EXC-993).

## What this PR contains (part A)

- This design.
- `internal/warmpool`:
  - `Attacher`, `DiskInspector`, and `LocalDisk` (the local-disk Attacher);
  - `KubeDiskInspector` (claim → volume → pinned server; the pods that mount a claim);
  - `Fence` and `Lease`;
  - `Writer`, the only way the pool writes to a Cluster or pod (token stamp, `resourceVersion` precondition, lease deadline);
  - `PlanNode` (pool sizing).
- Migration `000190_warm_disk_leases` and the Postgres lease store.
- `Hibernation`: a pause or resume of a pooled database, under the disk's lease and through the `Writer`.
- Flag `serverlesswarmpool` (`FEATURE_SERVERLESSWARMPOOL`), off by default and Kubernetes only. With it on, the boot builds the fence, the local attacher and the leased pause/resume, and refuses to start without them. Nothing else runs yet.

## Part B: the pool

Everything stays behind `serverlesswarmpool`, which is off.

- **`warmpool.KubeSteps`** is every Kubernetes action: fence and unfence (`cnpg.io/fencedInstances=["*"]`, plus `excalibase.io/warm-project` and `excalibase.io/asleep-since`), hibernate, in-place resize through the `resize` subresource, stamping the pod, reading the pod (what the kubelet *applied*, from `status.containerStatuses[].resources`, and `PodResizePending`/`PodResizeInProgress`), and asking the pod whether `postmaster.pid` is gone. Every write goes through `Writer`.
- **`warmpool.Pool`** runs the sequences, each under one disk lease that it renews while it waits:
  - `SleepWarm`: suspend the backup → stop the watchers → fence → Postgres stopped → shrink → size applied. A stop or fence that fails hands the backup back and restarts the watchers through `AfterWake`: the database still serves. Until part C wires `AfterWake`, that failure returns `ErrWatchersStopped`, so it is never silent.
  - `SleepCold`: the same, then hibernate and wait for the pod to go. The fence stays on.
  - `Warm` (planner, cold → warm): hibernation off with the fence on; the pod starts fenced at full size; shrink. A warm that fails after the pod came back hibernates the database again, so no full-size pod is left that the planner counts as warm and nothing would shrink.
  - `Cool` (planner, warm → cold): hibernate a fenced database.
  - `Wake`: (cold: hibernation off, pod starts fenced) → `Attach` → grow to the sold size → the kubelet reports it applied → `Attach` again → stamp the pod → unfence → pod Ready → resume the backup → `AfterWake` (part C restarts the watchers). A resize the node calls `Infeasible`, or one that is never applied, stops the wake with the fence still on.
  - Every action is audited (`database.<action>`, actor `system:warm-pool`, with the disk, the lease token, the duration and the outcome) and counted (`excalibase_warm_pool_steps_total`, `excalibase_warm_pool_step_seconds`).
  - These are internal Go functions. Part C calls them from the API, Studio, MCP and the waker; no route exists.
- **`warmpool.Loop`** runs `PlanNode` for every server on the leading replica, once a minute. It cools first, then warms. A disk whose action failed waits 30 s, doubling to 30 min. `excalibase_warm_pool_plan` exports each pass.
- **`warmpool.KubeSource`** lists the sleepers: Clusters labelled `excalibase.io/serverless=true` that the pool fenced, read per project namespace, of projects whose stored status is `ACTIVE`. A paused project is its owner's, and the planner never warms it. The list is read once per pass, and a pass can run for minutes, so a warm also asks again for the project's status once it holds the disk's lease (`PoolConfig.Active`). A pause records `PAUSING` before it takes that lease, so either the warm reads `PAUSING` and leaves the database alone, or the pause meets the warm's lease, stays `PAUSING`, and is retried after it. The sold size is the Cluster's limits and the server comes from the disk's volume. One it cannot read fully is left out and logged.
- **ReadWriteOncePod.** `PostgreSQLClusterOpts.Serverless` (from `ProvisioningRequest.Serverless`, never read from a caller) labels the Cluster and sets `spec.storage.pvcTemplate.accessModes: [ReadWriteOncePod]`. CNPG reads the template only when it creates a claim, so existing claims keep their mode. A plan change keeps the template. A caller's tag cannot set the label.
- **Asleep, not unhealthy.** `k8s.ClusterWarmFenced` is the pool's own fence only: a Cluster labelled `excalibase.io/serverless=true` whose fence lists `"*"`. Any other fence, such as an operator's `kubectl cnpg fencing on` on one instance of an always-on database, reads exactly as before the pool existed. `k8s.ClusterAsleep` (hibernated, or warm-fenced) is used wherever the platform reads CNPG readiness:
  - the paused-backup sweeper keeps an asleep database's backup off, and `ConfigureBackup` creates it suspended;
  - the WAL-archive alert still skips a paused (hibernated) always-on cluster, but reports a database asleep in the pool: it sleeps most of the time, and its `ContinuousArchiving` condition is the last its instance wrote, so a failure from before the sleep or from its shutdown stays visible. A pooled database that is hibernated in a project its owner paused or is pausing is quiet, the same as a paused always-on cluster (`WALArchiveMonitor.SetPausedNamespaces`); if the paused list cannot be read, nothing is hidden;
  - maintenance leaves a database asleep in the pool alone (`ErrMaintenanceAsleep`) and records why for its owner each window it sleeps through, so one left on an old image is never silent;
  - the restore guard treats an asleep source as not serving;
  - the provisioner's status reads `Asleep`.
- **Pause and resume of a pooled database.** A pause flips hibernation under the disk's lease, through the `Writer` (part A), and keeps the fence. A resume of a database asleep in the pool is the pool's own `Wake` (hibernation off, grow, unfence, Ready, backup back), under the lease; with the flag off it is refused with `ErrClusterFenced` before anything is written, rather than starting a fenced pod outside the pool's lease and budget.
  - Checked and unchanged: the copies reconciler only raises a rule on ready copies; the CLI discovery and major upgrade read `status.phase`, which stays healthy; the Studio and the admin console read the stored project status, not live readiness.
- **RBAC**, only while the flag is on: `get` on PersistentVolumes (cluster role), `update` on pods and `update`/`patch` on `pods/resize` (tenant role). `charts/provisioning/tests/warm-pool-rbac.sh` checks both ways.

Measured on k3d (k3s v1.35, CNPG 1.30.1), through the pool's Go code as provisioning's service account with the chart's roles (`internal/warmpool/pool_live_test.go`, tag `live`). The claim came out `ReadWriteOncePod`, and a stale holder's shrink and Cluster write were refused by the stamped token. The pod kept its UID across every cycle, and no rows were lost:

| Action | Took |
|---|---|
| Wake from warm (5 runs) | 13.0 to 13.8 s |
| Wake from cold | 12.6 s |
| Sleep warm, 25 s after a wake | 26 to 27 s (CNPG's ~20 s restart sleep) |
| Cool | 16 s |
| Warm, cold to warm | 7 s |

A wake takes 13 s, not part A's 0.3 to 0.8 s, because the pool waits for the pod's Ready. The kubelet checks it at the readiness probe's period: CNPG's default is 10 s, and part A's proof cluster set 1 s. The first k3d run caught the reverse case. Postgres was gone, yet the pod still read Ready, so a sleep now ends only once the pod reads not Ready. A shorter readiness period for serverless clusters belongs with the wake latency work (EXC-993).

Left for part C or later:
- Multi-copy (paid) databases: the source skips a Cluster with more than one instance. Fencing every instance is designed above but the pool acts on one pod.
- Restarting the watchers after a wake: the `AfterWake` hook exists; the control plane, which holds their credentials, wires it in part C.
- Falling back to a cold wake when a grow stays pending: the wake returns the error with the fence on; the waker (EXC-995) decides.
- The readiness probe period on serverless clusters, which sets the wake time (see above).
- The stored status of an asleep database (part C), and setting `ProvisioningRequest.Serverless`.

## Part C, step 3 (EXC-995): idle sleep, the waker and the room check

Written 2026-12-12. Everything stays behind `serverlesswarmpool`, which is off. With it off nothing below is built, and the platform behaves as before.

### Idle: when does an awake serverless database sleep?

A database cannot be judged by its connection count. The engine's tenant pool keeps `minimumIdle(1)`, replaces that connection every 15 min (`maxLifetime`), runs a `SET` on each new one and pings idle ones with an empty query (`TenantDataSourceFactory`, `ConnectionBounds`). The CDC watcher holds a logical replication session for as long as it runs.

So the leader samples each awake serverless database once a minute, as `postgres` over the pod's own socket (an exec, as `PostgresStopped` does; nothing it runs touches the app databases), and keeps the previous sample in memory. A sample counts as **activity** when any of these holds:

1. A client session that is not the platform's own (`postgres`, `streaming_replica`, `cdc_watcher`, `excalibase_scheduler`) is not idle and is running more than housekeeping. Housekeeping is an empty query, `SELECT 1`, `SET`, `RESET`, `SHOW` and `DISCARD`. A session left `idle in transaction` always counts.
2. Such a session finished a statement that is not housekeeping since the previous sample.
3. `pg_stat_statements` counted more calls for client roles in the app databases, `SELECT <number>` left out: a client connected, queried and left between two samples. Utility statements are not tracked (`track_utility = off`), so a connection that only ran DDL and left between two samples is not seen.

Session and row counters (`pg_stat_database`) are not used: they cannot be told apart by role, so the scheduler's poll, the metrics sampler and background rows kept every database awake.

Anything the detector cannot read, a first sample, a counter that went back (Postgres restarted) or a database's stats reset all count as activity: a wrong "idle" cuts a live user, a wrong "busy" only delays a sleep. The idle time is `SERVERLESS_IDLE_MINUTES`, default 30.

Known gaps, said here so they are not lost:
- A statement that reads no table and is followed by a ping before the next sample (rule 2 sees the ping) is missed; rule 4 covers every statement that reads a table.
- An autovacuum or autoanalyze run, or a metrics exporter reading the app database, counts as activity. That keeps a database awake longer, never shorter.

### The sleep trigger

`warmpool.SleepLoop` runs on the leading replica once a minute. It looks at Clusters labelled `excalibase.io/serverless=true` that are awake, have one instance, belong to an `ACTIVE` project and have a public endpoint Service. For each one idle long enough:

1. Route its public port to the waker on the server holding its disk, and wait until that waker says it listens on the port. No waker there, or no answer, means no sleep.
2. `Pool.SleepWarm`. The planner may cool it later.
3. A sleep that failed before the fence leaves the database serving, so the route goes back to the database. One that failed after the fence keeps the route: the next connection wakes it.

A database with no public endpoint is not put to sleep: nothing could wake it on a connection yet.

### The waker

One per server: a DaemonSet in the platform namespace, running `excalibase-waker` from the provisioning image. It holds no credentials of its own beyond its Kubernetes service account token.

- **Routing.** The public endpoint stays one LoadBalancer Service on its port (EXC-410), so MetalLB, Cilium and `loadBalancerSourceRanges` are untouched. While the database sleeps, the Service has a selector no pod carries (so the EndpointSlice controller keeps no endpoint of the database on it), and an EndpointSlice of ours (`endpointslice.kubernetes.io/managed-by: waker.excalibase.io`) points the port at the waker pod's address on the same port number. Waking puts the CNPG selector back and deletes the slice. A re-render of the Service while it is routed (an allow-list change) keeps the route.
- **Routes.** The table `serverless_waker_routes` (migration 000192) holds the routed ports per server. Each waker calls `POST /internal/waker/routes` every second with the ports it listens on and gets back the ports routed to its server; the control plane records them with the waker's address as the connection shows it, which is the "it listens" step above. A route moves `sleeping` (routed, the sleep under way) to `asleep` (the sleep done) to `awake` (woken, with the database's address). The leader's pass repairs a route left behind: an awake database's port goes back and its route is dropped; an asleep database without a listening route on its disk's server is routed again.
- **Waking.** On a connection the waker reads nothing from the client. It calls `POST /internal/waker/wake` with the port, once per port however many clients wait. The control plane maps the server and port to the database, runs the room check and `Pool.Wake`, routes the port back to the database and answers with the pod's address. The waker dials it and copies bytes both ways, so TLS stays end to end. That connection stays on the waker until it closes; new ones go straight to the database. For 30 s after a wake the waker still sends a late connection to the address it was given.
- **Who can reach it.** Clients only, from outside the cluster, and on Cilium only: the chart renders a CiliumNetworkPolicy admitting the `world` entity when `waker.ciliumPolicy: true` is set explicitly. The chart does not infer Cilium from the cluster's API list (the CRDs can outlive the CNI), so the value must match the running CNI. With the flag on and `waker.ciliumPolicy` not true, the chart refuses to render, and provisioning (told by `SERVERLESS_WAKER_INGRESS=cilium`) keeps the idle sleep off. A source-range way in for other CNIs is not offered: with kube-proxy's default `externalTrafficPolicy: Cluster`, a client's address is masqueraded to a node address, so a CIDR list either drops every client (the database sleeps and is never woken) or, once node ranges are listed, admits pods whose traffic a node masquerades (the cross-tenant hole). `externalTrafficPolicy: Local` on the public Service while it is routed to the waker would keep the client address and is a possible later option. Not tested on a real Cilium or against a masquerading node.
- **Waiting.** An answer of "wait" (no room, another replica holds the disk's lease, or the sleep is still under way) is retried every second. A client is held up to 90 s, which covers a cold start, then the waker closes the connection. The control plane runs a wake on its own 100 s budget, so a waker that hangs up does not cut it short.
- **Auth.** Both routes take only the waker's projected service account token (audience `excalibase-waker`). The control plane checks it with a TokenReview, requires the waker's service account, and takes the server from the token's `authentication.kubernetes.io/node-name`. A waker reads and wakes only its own server's routes.
- **Abuse.** A port scan would wake every sleeping database. The waker caps held connections per port (32) and in total (1024), and the control plane runs one wake per database at a time. There is no limit per client address: the LoadBalancer may SNAT, so the waker can see the server's address for every client. A scan costs wakes, never data: the database still asks for its password and certificate.

### The room check: no overselling

Before a wake grows anything, the database's server must have room for what the wake adds: the sold size minus what the pod holds now (a warm pod) or the whole sold size (a cold one). Free room is the server's allocatable less every request less the admission headroom, as `PlanNode` counts it. Without room the wake does not start and answers "no room": the waker holds the client and asks again. An awake database therefore always holds its full sold size; a wake never takes from it.

Wakes on one server run one at a time in a replica, so two wakes cannot both pass one check. Across replicas the kubelet's own resize admission is the last guard: it never allocates past the server's allocatable, and the pool lifts the fence only once the kubelet reports the sold size applied.

### Left over from part B

- **`AfterWake`** restarts the watchers: it takes the project's lease for a watcher restart (an `ACTIVE` project only) and runs `RestartReplication`, retrying for up to 30 s while another operation holds the project. A user's resume wakes through `Pool.WakeOnResume`, which skips it: the resume restarts the watchers itself. A wake whose database serves but whose watchers did not restart returns `ErrWatchersStopped`; the waker still serves the client.
- **`ApplyCRD` in the provision path** replaced the whole Cluster, which would drop the fence, hibernation and lease token annotations of a database the pool manages. With the flag on, a re-apply onto an existing Cluster now carries those annotations over and sends the `resourceVersion` it read, so a pool write in between makes it conflict instead of being overwritten.
- **Fast probes.** A serverless Cluster sets `probes.readiness.periodSeconds: 1` and `probes.startup.periodSeconds: 1` with `failureThreshold: 3600`, so the start budget stays one hour (EXC-986: 12.5 s wake to 4.1 s). It also makes CNPG's sleep after lifting a fence 2 s instead of 20 s.

### Not in this step

- Clients inside the cluster: the engine and hosted apps connect to the `-rw` Service, which has no waker. A database they alone use sleeps after the idle time and they fail until something wakes it. EXC-986 proposes that the engine calls the wake on a connect failure; that is not built.
- Only the main IPv4 public Service is routed. The IPv6, DocumentDB and read-address Services keep pointing at the pod and refuse while it sleeps.
- Studio, the API and MCP (EXC-996), and setting `ProvisioningRequest.Serverless`.

## Not in part A or B

- **Part C, the per-database option:**
  - "serverless" beside "always-on" in the API, Studio and MCP;
  - wiring the idle trigger and the waker (EXC-995) to the warm path.
- **Network disks (EXC-997):** a second `Attacher` behind the same interface. Its attach is real (pre-connected NVMe/TCP namespace, see EXC-986). It needs a CSI path or a CNPG change to put a network volume under the instance pod's claim. Not designed here.
- **Single-host Docker/Podman:** not covered. The flag is refused there, like the SSH bastion. A single host has no CNPG. Its equivalent would be a stopped container with its volume, which is a separate design.
- **Unmeasured:**
  - wake through the Cilium LoadBalancer;
  - a real OVH node and an LVM volume;
  - resize on a busy node (pending or deferred resizes).
