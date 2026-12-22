# Edge functions on a single host

A single host can run each project's function runtime as its own gVisor container, the
counterpart of the cluster's per-project Deployment. It is off by default.

## Turn it on

It is on once the install names a runtime image and the secret that guards it. In the install's
`.env`:

```
DENO_RUNTIME_IMAGE=excalibase/deno-runtime@sha256:<digest>   # pinned; a tag like :latest stops the server
DENO_RUNTIME_SECRET=<a long random value>                    # shared by provisioning and the runtimes
```

Releases 1.10.0 and 1.10.1 also need `FEATURE_FUNCTIONRUNTIMEDOCKER=true`.

It needs app hosting on (`APP_HOSTING`) and gVisor (`runsc`) registered with the container engine
(`APP_SANDBOX_RUNTIME` is `runsc`, the default). Without gVisor, functions answer 503 and nothing
is started: tenant code never runs on the host's kernel, and there is no opt-out.

## What it does

- One container per project, named `excalibase-fn-<hash>`, on its own network
  `excalibase-net-fn-<hash>`. Provisioning joins that network to call the runtime; nothing else does. The engine proxy admits it only on a network that carries the managed and `function-runtime` component labels, not on one that merely has the name.
- The runtime runs as a non-root user with every capability dropped, no new privileges, a process
  limit, and the plan's CPU and memory limits.
- A changed allowlist, secret or image replaces the container, which loses what was deployed to it;
  the next deploy brings the functions back.

## What is not the same as Kubernetes

- **The outbound fence is the host firewall's, held to the allowlist's ports.** The runtime's network has no
  route off the host unless the operator gave apps egress (`APP_EGRESS`) and the project has an allowlist: a
  project with none gets an internal network, as the cluster opens its internet rule only for a project with one.
  With a route, the network's bridge is `exnetz<hash>`, under the project bridges' `exnet+`, so the host
  firewall's project-bridge rules close the host, private ranges and cloud metadata, and on top of them the
  bridge reaches the internet only on the TCP ports its allowlist names (443 for an entry without a port), as
  the cluster's `networkpolicy` fence does. The network carries those ports in a label; the engine proxy writes
  them to `functions` beside the bridges file, and the firewall looks at that file every few seconds, puts its
  rules back after a reload or a flush, and drops a runtime's ports when its network is removed. A function
  bridge with no line in the file reaches no port at all, so a runtime made before its rule is in is closed,
  not open, and the proxy starts a runtime only on its own function bridge (one an older release left on a
  project bridge is remade on its next Ensure). Like the cluster's `networkpolicy` fence this holds ports, not
  names: which host on an allowed port is still the runtime's own permissions' to keep. Two things pass ahead
  of the port rule, as for every project bridge: DNS to the host's resolvers (UDP and TCP 53), and the edge's
  published 80 and 443, where the platform's own hosts land. The rule is on by default under the project
  wildcard (`HOST_FIREWALL_FUNCTION_BRIDGES`, `exnetz+`); only `HOST_FIREWALL_FUNCTION_BRIDGES=off` turns it off.
  The bridge's name covers its ports, so a changed allowlist makes a new bridge, closed until its line is written,
  and the old ports never outlive the old network. Without our firewall
  (`HOST_FIREWALL=off`, or rootless Podman) a runtime with a route is not made unless `APP_EGRESS_UNGUARDED=accept`
  says to run it unguarded. The runtime reaches provisioning only, never the project's database directly.
- **The plan's outbound cap needs the egress limiter.** With `APP_EGRESS_LIMITER_IMAGE` set, a runtime is capped as apps are (a qdisc set from a helper in its network namespace, set again after every engine restart); a plan change replaces the runtime, which loses what was deployed to it. Without the image, a runtime whose plan has a cap is not made.
- The runtime's secret is a file in a volume only that runtime mounts, read-only (the engine proxy allows exactly that mount); it is in no container configuration an engine client can read. The proxy also refuses to read or write the runtime's files through the archive calls. This needs a runtime image that reads `RUNTIME_SECRET_FILE`: any build of #824 or later (the CI pin is the trunk build `excalibase/deno-runtime:main-a5d6148`; no release tag has it yet). An older image exits at start for want of `RUNTIME_SECRET`, so every runtime stays down. A runtime made before this change keeps its secret in its environment until its next plan change or Ensure, which move or replace it.
