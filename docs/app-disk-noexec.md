# App disks cannot run what an app writes (EXC-844)

A customer app's disk is mounted `noexec,nosuid,nodev`. A file the app writes there cannot be run as the
app's command, preloaded as a library or loaded as an agent or a native addon, whatever it is called. The
app's root is already read-only; `/tmp` stays executable because runtimes unpack native helpers there
(sqlite-jdbc, Netty).

## Where it holds

| Surface | State |
|---|---|
| Single host, Podman | on, for every disk, when the app's container is next made: a redeploy, a resume from pause, a repoint or a resize that lowers it. A container that keeps running (the restart policy brings it back as it was after a crash or reboot) stays executable until one of those; a rollout that redeploys or pauses and resumes every app finishes it, and `GET /api/admin/attention/exec-disks` (platform admin session, read-only) gives the count and list of apps still on an executable disk, from the reconcile pass: the rollout is done when the count is 0 and the answer is neither stale (the latest scan failed) nor a 503 (no scan has succeeded yet). The scan reads only running or restarting containers, so one taken right after a reboot, before the restart policy has brought the apps back, can undercount: repeat it once they are up. |
| Single host, Docker | NOT yet. Docker has no per-mount noexec and drops it from volume options. The Docker route is its own PR on the same ticket (a per-disk host directory under a noexec root); until it merges a Docker host keeps its disks executable. |
| Kubernetes | NOT yet. A second app-disk StorageClass with `mountOptions: [noexec]`, off by default, is the next PR; turning it on and moving existing disks is a maintenance step for the owner (EXC-964). |

## What it does not stop

Interpreted code read from a writable path (a `-javaagent` jar, `node --require /data/x.js`, `PYTHONPATH`),
`data:` and URL loaders, inline code (`node -e`, `sh -c`), and anything an already running process copies to
`/tmp` and runs. The name-matching guard for environment variables and args is frozen: it catches the known
spellings and is not extended. Outbound controls (mining pools, network shape) stay.

## If your app breaks

Apps that keep executables on their disk (a HOME or cache holding Playwright or Puppeteer browsers, `pip
install --user`, native addons of community nodes) stop at the first run. Keep executables in the image or
under `/tmp`. Plain data, databases and uploads on the disk are unaffected.

## Where it is enforced

The mount option is set by provisioning when it creates the container. The engine proxy refuses any bind that
weakens it (an option other than rw, ro, noexec, nosuid, nodev, or fewer than those three), but it still admits
a bind with no options, so the proxy is a guard against mistakes and tenant-controlled values, not the place
that enforces noexec against a compromised provisioning service. Disk tool containers mount the disk exec; they
only run fixed commands from the tools image. CI runs the single-host boot on Docker only, so the Podman path is
covered by the unit tests and by running `TestRealPodmanDiskIsNoexec` on a Podman host.
