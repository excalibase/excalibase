# App disks cannot run what an app writes (EXC-844)

A customer app's disk is mounted `noexec,nosuid,nodev`. A file the app writes there cannot be run as the
app's command, preloaded as a library or loaded as an agent or a native addon, whatever it is called. The
app's root is already read-only; `/tmp` stays executable because runtimes unpack native helpers there
(sqlite-jdbc, Netty).

## Where it holds

| Surface | State |
|---|---|
| Single host, Podman | on, for every disk, at the next container start (a redeploy, a resume or a repoint) |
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
