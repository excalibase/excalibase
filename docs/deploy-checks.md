# Deploy checks: health-gated deploys and a pre-deploy command

A deploy that does not become healthy never replaces the one that is serving.
This applies to apps with and without a disk, on Kubernetes and on a single host.

## Settings

Set through `PATCH /api/projects/{project}/apps/{app}/` (send `If-Match: <version>`), Studio (container page, Deploy checks) or the MCP tool `update_app`.

| Field | Meaning | Limits |
|-------|---------|--------|
| `preDeployCommand` | Arguments that replace the image's CMD in a one-off container of the new image. Runs once, with the app's variables, before anything is switched. `[]` removes it. | Same limits as `args` |
| `preDeployTimeoutSeconds` | How long the command may run. 0 is the default, 300. | 10 to 1800 |
| `deployTimeoutSeconds` | How long the new copies get to become healthy. 0 is the platform default, 600. | 30 to 1800 |

The three settings are frozen into each deploy, so redeploying an earlier deploy runs the command it ran.

## What happens

1. The deploy is `pending` while the command runs. Studio says so; `spec.report.preDeploy.status` is `running`.
2. The command runs under the same sandbox runtime, read-only root, capability set and CPU/memory limits as the app, on the project's network, with no disk and not under the app's name. Its container or pod is removed afterwards, even on a timeout.
3. If it exits non-zero, times out or cannot start, the deploy is `failed` with `spec.report.stage = "pre-deploy"`. Nothing was applied, so the previous deploy was never touched. The output (the last 200 lines, secret values replaced by `[hidden]`) is in `spec.report.preDeploy.output`.
4. If it passes, the workload is applied and the deploy is `rolling` until the new copies are healthy.
5. If they are not healthy within `deployTimeoutSeconds`, the deploy is `failed` with `spec.report.stage = "rollout"`, the last log lines of the new copies are in `spec.report.logTail`, and `spec.report.rollback.outcome` says what became of the previous deploy:
   - `previous-kept`: it never stopped serving; the new copies were removed.
   - `restored`: an app with a disk has one writer, so the old copy was stopped to start the new one. It was started again.
   - `restore-failed`: putting it back did not work; `detail` says why.
   - `nothing-to-restore`: there was nothing serving to go back to: this was the first deploy, or the app ran no copies before it. The new copies are stopped (scaled to zero on Kubernetes, removed on a single host), so they do not keep crash-looping on your quota. Their last log lines stay in `spec.report.logTail`.

Putting the previous deploy back runs at the size the app has now (after a resize), within the plan's limit. It is a start like any other: if the organisation was suspended or the app was replaced meanwhile, nothing is started and the report says so.

## The gap of an app with a disk

A disk admits one writer, so the old copy stops before the new one starts. For an app with a disk that was serving, `spec.report.switch.gapMillis` is how long no copy was serving during the deploy (sampled every 200 ms from just before the apply, so a single host's stop of the old copy inside the apply is counted; it starts at the first sample that finds no copy ready, so an image pull while the old copy serves is not in it, and it is under-counted by at most one sample). "Ready" is when traffic can reach the app: a ready pod on Kubernetes, the container the edge routes to on a single host. MCP's deploy status shows it as `switch`. Studio shows it under the deploy. Apps without a disk, first deploys, deploys that failed or were rolled back, and deploys resumed after a platform restart have no switch report.

## One writer on the disk

A claim that is `ReadWriteOnce` is mounted by one node, not one pod. If a pod is evicted, or deleted on its node, the replacement can be scheduled while the old pod is still terminating, and both mount the volume. With `FEATURE_APP_DISK_RWOP=true`, every disk claim made from then on is `ReadWriteOncePod`: the scheduler keeps the replacement pending until the old pod is gone. Use it only on a cluster that supports it (Kubernetes 1.29 or later, a CSI driver). The scheduler alone enforces it: a pod created with `nodeName` set skips the scheduler and the check. Checked on openebs lvm-localpv 1.10.1 (Kubernetes 1.35, a volume group on a loop device, 2026-12-08): the driver provisions and mounts a `ReadWriteOncePod` claim, a second pod on the claim stays `Pending` (`PersistentVolumeClaim with ReadWriteOncePod access mode already in-use by another pod`) until the first is deleted and then starts with the data, and the platform's disk Jobs and deploys ran on such claims. A plain `ReadWriteOnce` claim on the same class was not safe from a second pod either: the second pod on the same node stayed in `ContainerCreating` with `verifyMount: device already mounted`, since lvm-localpv refuses a second mount on a node; the mode adds the scheduler's clear refusal in front of that failure. The prepared switch's spare Job mounts no disk, so it is not held by the claim. A storage class that refuses the mode leaves the disk's first Job pending until the disk timeout, and the deploy then fails with the disk error; check the class before turning the flag on.

This protects new disks only. Every disk made before the flag was on keeps `ReadWriteOnce` and the replacement-pod race above; the guarantee does not reach them until they are moved.

Existing claims keep `ReadWriteOnce`: the access mode of a claim cannot change. A disk moves to a new claim whenever the platform copies it (lowering a disk already does, and the copy makes the new claim `ReadWriteOncePod` when the flag is on). Moving every existing disk is a separate, planned change: stop the app, copy the disk to a new generation of the same size, switch, delete the old claim. It is not done silently by this flag.

## Disk apps: getting ready before the switch

With `FEATURE_APP_DISK_PREPARED_SWITCH=true`, an app with a disk is prepared while its old copy still serves, so the gap is only the stop and the start:

- Kubernetes: a short-lived Job runs a spare pod of the new image on the node the old pod is on, to pull the image there, and is deleted at once. It mounts no disk, carries no variables and no service account token, asks for 10m CPU and 128Mi memory (a gVisor sandbox does not start in 16Mi), and is owned by the app's Deployment with a five-minute deadline, so deleting the app or a crashed platform cannot leave it behind. Its command is the root directory, which no image can execute, so the container is created once the image is there and never starts: no code of the image runs, whatever the image ships. It pulls with a copy of this deploy's registry login under its own name, removed with it. The deploy request returns at once; the pull and the switch run in the deploy's watch. If the registry refuses the image the deploy fails with the old copy still serving. A spare that cannot run for another reason (a full node, a sandbox that cannot start it) ends the wait when its pod fails, or after two minutes if it only sits there pending, and the switch goes on without the saving. An app whose image is not pinned to a digest is still asked about by the registry when the new pod starts; the saving is the layers.
- Single host: on Docker the new container is created, not started, before the old one stops. It starts once the old one is gone, so only one container ever runs on the disk. On Podman the old copy stops first and the new one is created after, as in an unprepared deploy: Podman's restart service starts every container with a restart policy, a created one too (checked with `podman start --all --filter restart-policy=unless-stopped`), so a reboot in the gap between create and stop would run two writers. Docker's daemon restarts only what was running before it went down; that is read from its restore code, not tested here.

While the new copy is made ready the report says `spec.report.stage = "prepare"`. A deploy the platform lost while in that stage fails with nothing switched and no rollback, so the copy that serves is left alone.

With the same flag the disk app is also probed faster: a startup check every second (so the app is routed the moment it first passes its health check, where the stock check first looks at 5 s and then every 10 s) and a readiness check every 2 s. The drain sleep before the pod stops is 3 seconds for these apps instead of 10: the new pod cannot start until the old one is gone, so in the extra seconds nothing is served. On a single host the route moves to the new container as soon as it has answered once; the deploy is still watched and is rolled back unless the container then stays ready for the whole settling time before the deploy timeout. A health path such a disk app answers with a 4xx fails the deploy after about two minutes too, as for a stock app (`spec.report.stage = "rollout"`, the reason names the path and the status). The kubelet keeps only the first events of a pod, so the check reads those: the app answered 4xx on at least its first 10 startup checks, nothing else followed, and it is still not ready after two minutes. An app that refuses its path at first and then answers 503 is failed too; one that is ready within two minutes never is. Nothing is probed from the platform.

### Measured gap

Measured with a request loop (a request every 25 ms through the edge on Kubernetes, one after another from the edge container on a single host) against an app that answers at once, over 5 deploys each, on 2026-12-08. The gap is from the first failed request to the last, so it is the time nothing served; a real app adds its own stop and boot time on top.

| Where | Prepared switch off, p50 / max | On, p50 / max |
|-------|-------------------------------|---------------|
| Kubernetes (k3d, one node), local-path, `ReadWriteOnce` | 24.0 s / 24.0 s | 6.6 s / 7.4 s |
| Kubernetes (k3d, one node), openebs lvm-localpv, `ReadWriteOncePod` | 23.6 s / 29.4 s | 6.6 s / 7.0 s |
| Single host (Docker), image already there | 40 ms / 59 ms | 69 ms / 69 ms |
| Single host (Docker), image pulled by the deploy | 40 ms / 69 ms | 49 ms / 59 ms |

On Kubernetes the flag cuts the gap by about three quarters: the off figure is the 10 s drain sleep, the old pod's stop, the new pod's start and the stock readiness check (first at 5 s, then every 10 s), the on figure has the 3 s drain and the 1 s startup check. The 6.6 s that remains is what the plan names as the floor for a stop-then-start swap on one volume (the old pod must be gone before the new one mounts the disk); going lower needs two pods on the disk, which the platform does not do. `ReadWriteOncePod` on lvm-localpv made no difference to the gap. On a single host the swap is a container stop and start, so the platform's part is under 100 ms and the flag changes nothing measurable: the new image is pulled before anything stops with or without it, and the differences in the table are within the loop's resolution (10 ms per step, one loop iteration). Network block storage (detach and attach) was not measured and will be slower than the local volumes above.

Reproduce: `LIVE_KUBECONFIG=<kubeconfig> LIVE_DISK_STORAGE_CLASS=<class> LIVE_DISK_RWOP=1 go test -tags=live ./internal/service/ -run TestLiveDiskDeployGap` (Kubernetes) and `LIVE_DISK_GAP=1 LIVE_DISK_GAP_COLD_IMAGES="busybox:1.35.0 busybox:1.36.0" go test -tags=integration ./internal/dockerapps/ -run TestRealEngineDiskDeployGap` (single host; `LIVE_DISK_GAP=cold` makes each deploy pull a new image).

Off by default.

## Blue-green deploys (`FEATURE_APP_BLUE_GREEN`, Kubernetes and a single host, off by default)

With `deployStrategy: "blue-green"` the new version runs beside the old one instead of replacing it pod by pod. Set it through `PATCH .../apps/{app}/`, Studio (Deploy checks, Deploy strategy) or the MCP tool `update_app` (`deploy_strategy`, `standby_minutes`).

| Field | Meaning | Limits |
|-------|---------|--------|
| `deployStrategy` | empty or `rolling` is the rolling update every app has. `blue-green` needs the feature on and an app with no disk. | enum |
| `standbyMinutes` | How long the old copies keep running after the switch. 0 is the platform default (`APP_STANDBY_DEFAULT_MINUTES`, 15). | 0 or 1 up to `APP_STANDBY_MAX_MINUTES` (default 60) |

What happens: the new version starts in the idle one of the app's two slots with all its copies, and traffic does not move until every copy is ready. One update of the Service then moves all traffic at once, and the old copies are kept running until the standby time passes; a sweep on the leading replica stops them then (it reads the cluster, so a restart loses nothing). A new version that never becomes ready is removed, the old one never stopped serving, and `spec.report.rollback.outcome` is `previous-kept`.

`spec.report.strategy` says how the deploy reached traffic: `kind`, `phase` (`standby` while the old copies wait, `switched` when none were kept, `aborted` when the new version never served) and `standbyUntil`. MCP's deploy status shows it as `strategy`.

A deploy that asked for blue-green but ran as a rolling update says why in `spec.report.strategy.unavailable`: the feature is off, the app has a disk (one writer), it runs no copies, its port, internal ports, egress or database variables differ from the version serving (the two slots share the Service and the network policies), or nothing was serving yet. An app that already serves from its second slot and does not ask for blue-green still deploys safely: the new version starts in the idle slot, runs its pre-deploy command first, and takes traffic in one switch with no warm copies kept, so turning the feature off never leaves it serving an old version. A deploy of no copies scales the serving slot to zero in place. An app that serves from its second slot cannot take a disk until a deploy has moved it back to the first slot; the deploy that adds the disk is refused and says so. A pre-deploy command runs in every case, blue-green included, before the new copies start beside the old ones.

Limits to know:
- The pre-deploy command, and so any migration, runs while the old version keeps serving, through the wait for the new copies and then the whole standby. Write migrations as expand and contract: the old and the new version must both work on the schema while they overlap.
- The old copies are billed while they run. A standby keeps them out of the plan's CPU and memory budget, but your credit pays for the time. Surge billing is not wired yet, so on this build they are not charged: leave the feature off in production until it is.
- A platform restart in the middle of a blue-green deploy fails that deploy and removes the new copies (the old version kept serving); deploy again.
- Connections already open (WebSockets, database connections) stay on the old copies until they end or the standby does. On a single host the old copies are cut from the project network 30 seconds after the switch, so any connection still open to them then (another app's, or an idle one the edge kept) is closed.
- The new version and the old one run at once, so a change that makes them write shared data incompatibly is as unsafe as in a rollback.
- Switching back: inside the standby, `POST /api/projects/{project}/apps/{app}/switch-back` with `{"deployId": "<spec.report.strategy.standbyDeployId>"}` and `If-Match` set to the app's version (Developer; Studio's Switch back button on the deploy that serves; MCP `switch_back_app`) sends all traffic to the warm copies in one update, with no deploy and no new copies. The switch is a new entry in the deploy history that carries the config of the version now serving, so rollback, the registry's keep list, a resume and the plan limits all follow it, and the app's own settings become that version's, written in the same transaction as the entry: the next edit starts from what runs. A switch pins the app to that version's image digest until the image is set again, so the image watcher does not deploy a newer image over it. A window holds at most 4 switches (409 after that), so switch entries cannot fill the keep list and the rollback window (10 entries each); a real deploy starts a new window. The plan budget is asked before traffic moves: a version larger than the budget now allows is refused with 409 and the budget's own message, and nothing moves. A switch never extends the window: the version that stops serving stays warm only until the end of the window the deploy that made it set, so switching back and forth does not keep two sets of copies up. A call that moved traffic but could not write the route answers 502 after recording the switch; the same call again writes the route and answers 200. It answers 404 while the feature is off, 412 when `If-Match` is not the app's current version, and 409 when there is no standby, the window ended, a deploy is running, the app is busy, or the two versions differ in port, internal ports, egress or database variables; after the window go back with a redeploy of the earlier deploy. Database migrations the newer version ran are not undone: switch back only when the earlier version works with the database as it is. It needs an app with no disk, like blue-green itself. Not built yet: letting an app that stopped its copies after the window restart them with one click.

On a single host (Docker or Podman) the same rules hold, and the runtime differs only in how the two versions run. The new version starts as containers beside the old ones, which keep serving. The edge moves in one write of the app's route file once every new container is ready, and the old containers keep running with no route until the end of the window. A switch back writes the route again, so it creates and stops nothing. At the end of the window the old containers are stopped and removed; the stop time is kept in the app's record on the host, so a restart of provisioning does not lose it, and the same sweep that retires Kubernetes standbys ends them. The warm containers request CPU and memory like the serving ones, so they count in the host's capacity check, which admits a blue-green deploy only when the host has room for a whole second set of copies. The app's internal name on the project network follows the route: only the routed containers carry it. The new containers get it just before the edge moves. The warm ones keep it for 30 seconds after the move (the time an app is given to stop), so work still on them finishes, then lose it by being taken off the network and put back without it, which cuts any connection still open on them. The sweep does the same from the record after a restart, and provisioning writes every route file again from its record at start. A copy with a plan egress cap is capped again after it is put back, and stopped if that fails.

## Limits to know

- The pre-deploy command is a short surge outside the plan budget, like the extra copy of a rolling update. It is bounded by its time limit and its pod size is the app's own.
- A failed new version may already have changed your data. A migration that ran before the failure, or a new version that wrote to the disk or the database, is not undone by the rollback: the old version then runs on that data. Write migrations that the previous version can still read (add a column, then drop the old one in a later deploy).
- Only developers and above can read `spec.report.logTail` and `spec.report.preDeploy.output`, since they hold what the app printed. Viewers see the verdict (stage, status, rollback) without them.
- The command runs without the app's disk (the serving copy holds it, and a volume admits one writer).
- A pre-deploy run that outlives the platform process is failed as interrupted: at once when the platform starts, otherwise after its limit plus two minutes. A leftover one-off container on a single host is removed by the periodic sweep once it is past that time, and with the app.
- `spec.report` is stored inside the deploy's `spec` document; no schema migration.
