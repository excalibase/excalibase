# App disks cannot run what an app writes (EXC-844)

A customer app's disk is mounted `noexec,nosuid,nodev`. A file the app writes there cannot be run as the
app's command, preloaded as a library or loaded as an agent or a native addon, whatever it is called. The
app's root is already read-only; `/tmp` stays executable because runtimes unpack native helpers there
(sqlite-jdbc, Netty).

## Where it holds

| Surface | State |
|---|---|
| Single host, Podman | on, for every disk, when the app's container is next made: a redeploy, a resume from pause, a repoint or a resize that lowers it. A container that keeps running (the restart policy brings it back as it was after a crash or reboot) stays executable until one of those; a rollout that redeploys or pauses and resumes every app finishes it, and `GET /api/admin/attention/exec-disks` (platform admin session, read-only) gives the count and list of apps still on an executable disk, from the reconcile pass: the rollout is done when the count is 0 and the answer is neither stale (the latest scan failed) nor a 503 (no scan has succeeded yet). The scan reads only running or restarting containers, so one taken right after a reboot, before the restart policy has brought the apps back, can undercount: repeat it once they are up. |
| Single host, Docker | on under runc, for every disk created after the root is set up. NOT verified under gVisor (`runsc`, the installer's default sandbox): the flag is a host mount flag and gVisor may ignore it; until that cell is run it is not claimed as covered there. Docker has no per-mount noexec and drops it from volume options, so each disk is a directory of its own under a root the installer mounts noexec (below). A disk made before stays where it was, executable, until it is lowered (copied to a new generation). |
| Kubernetes | Not covered. An app-disk StorageClass with `mountOptions: [noexec]` can be named with `APP_DISK_STORAGE_CLASS`; the boot refuses it unless the class mounts `noexec`, `nosuid` and `nodev`, and, because apps run under gVisor there, until `APP_DISK_NOEXEC_GVISOR_VERIFIED=true` says the option holds in the sandbox. Existing disks stay on their class. |

## What it does not stop

Interpreted code read from a writable path (a `-javaagent` jar, `node --require /data/x.js`, `PYTHONPATH`),
`data:` and URL loaders, inline code (`node -e`, `sh -c`), and anything an already running process copies to
`/tmp` and runs. The name-matching guard for environment variables and args is frozen: it catches the known
spellings and is not extended. Outbound controls (mining pools, network shape) stay.

## If your app breaks

Apps that keep executables on their disk (a HOME or cache holding Playwright or Puppeteer browsers, `pip
install --user`, native addons of community nodes) stop at the first run. Keep executables in the image or
under `/tmp`. Plain data, databases and uploads on the disk are unaffected.

## Docker: the noexec root

`deploy/single-host/app-disk-root.sh` (run as root, once) makes `/var/lib/excalibase-app-disks`, owned by the
engine proxy's user, on a bind mount of its own with `noexec,nosuid,nodev`, kept across reboots by a systemd
mount unit ordered before Docker. `init.sh --apps` refuses to write `.env` on Docker until that mount exists
and then names it (`APP_DISK_ROOT`, plus `COMPOSE_FILE` adding `compose.app-disks.yaml`). An install made
before this: run `app-disk-root.sh --env-file .env`, then `docker compose up -d`.

The engine proxy makes each disk's directory (`<root>/<volume name>`, through a handle on the root, never a
path; one that exists is an error) and admits an app disk only as a bind of exactly that directory, with no
other option. It removes the directory after the engine removed the volume, and at start it removes the
empty ones whose volume is gone. Provisioning empties a disk's files before removing its volume, because a
bound directory keeps its data when Docker removes the volume. The proxy refuses to start when the root is
not mounted noexec, nosuid and nodev, or when the engine remaps user ids (`userns-remap`).

A disk with no marker counts as not protected: `GET /api/admin/attention/exec-disks` also lists, on Docker, every
running app whose volume is not bound under the noexec root, with the reason "created before noexec" (and "disk
could not be read" when the engine cannot say), so the count reaches 0 only when no old disk is left running.

The root is owned by a dedicated uid (`APP_DISK_UID`, default 61000) that the script refuses to give to an
account that can log in, and the proxy runs as it: whoever holds that uid could plant a symlink in the root
that Docker follows as root. A `docker.service` drop-in (`RequiresMountsFor`) keeps Docker from starting when
the mount is missing, so the directories are never run from an unmounted root. That drop-in covers a stop of the mount unit, not a plain `umount` of the root while Docker runs: the proxy checks its own view of the root, so an operator must not unmount it by hand. The proxy refuses to create an
app disk on Docker when no root is configured, so a host that has not run `app-disk-root.sh` fails loudly
instead of keeping executable disks. Not covered: an image that declares `VOLUME` at the disk's path gets an anonymous, executable Docker volume there during the short pre-deploy container (the proxy never sees an image's own volumes); gVisor (`runsc`) on Docker has not been run against this;
the flag is a host mount flag and gVisor may ignore it, which would leave the control off there. The
exec-disks list shows such disks with the reason `sandbox not verified` instead of counting them protected.

Because the proxy runs as that uid, a `bridges-owner` service in `compose.app-disks.yaml` hands the proxy's
bridges volume (the host firewall's file and the stopped record) to it before the proxy starts.

## Where it is enforced

The mount option is set by provisioning when it creates the container. The engine proxy refuses any bind that
weakens it (an option other than rw, ro, noexec, nosuid, nodev, or fewer than those three), but it still admits
a bind with no options, so the proxy is a guard against mistakes and tenant-controlled values, not the place
that enforces noexec against a compromised provisioning service. Disk tool containers mount the disk exec; they
only run fixed commands from the tools image. CI runs the single-host boot on Docker only, so the Podman path is
covered by the unit tests and by running `TestRealPodmanDiskIsNoexec` on a Podman host.
