# Edge functions on a single host

A single host can run each project's function runtime as its own gVisor container, the
counterpart of the cluster's per-project Deployment. It is off by default.

## Turn it on

In the install's `.env`:

```
FEATURE_FUNCTIONRUNTIMEDOCKER=true
DENO_RUNTIME_IMAGE=excalibase/deno-runtime@sha256:<digest>   # pinned; a tag like :latest stops the server
DENO_RUNTIME_SECRET=<a long random value>                    # shared by provisioning and the runtimes
```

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

- **No outbound fence.** The project's allowlist is enforced by the runtime's own permissions only.
  The network has no route off the host unless the operator gave apps egress (`APP_EGRESS`); then
  a function reaches whatever the host can, within its allowlist.
- **No plan bandwidth cap.** The outbound cap of the Free plan is not applied to function runtimes.
- The runtime's secret is in the container's environment, readable by anyone with engine access.
