# Network metering

EXC-844. The platform measures how many bytes each customer app receives and
sends, once a minute, for the plan's monthly egress allowance ([egress-cap.md](egress-cap.md))
and for usage views. The meter itself only measures and stores. It never stops or limits an app.

It has no switch. On Kubernetes it runs once the chart's `netmeter.enabled` has given the platform the rights and
the kubelet's CA (see below), and on a single host when it can read the Docker engine's stats; where it cannot,
the server logs `net meter: ... off` at start.

## What is stored

- `app_net_samples`: one row per app per minute (instances, rx and tx bytes
  per second, the busiest single instance, and the owner and plan the project
  had at that minute), kept 48 hours.
- `app_net_hourly`: one row per app per finished hour (averages and the
  maximum, with the same owner and plan), kept 32 days.

Rows are removed by whole hours: minutes go once the hour that holds them is
more than 48 hours old, hourly rows after 32 days. A finished hour is rolled up
once and never rebuilt, so the hour at the edge of the window keeps its full
figures.

No IP address, DNS name or payload is read or stored; only byte counts. The
tables have no foreign keys, so the history outlives a deleted app.

## Kubernetes

Provisioning reads each node's kubelet at `https://<node IP>:10250/stats/summary`
with its service account token and keeps only pods labelled as customer apps
(`excalibase.io/component=app`, managed by provisioning). Databases and build
jobs are not metered. A project's function runtime is metered too and counts
toward the allowance; sites are not metered.

Enable it in the chart with `--set netmeter.enabled=true`. That:

- grants the role `list` on `nodes` and `get` on `nodes/stats` (never
  `nodes/proxy`);
- mounts the CA that signed the kubelets' serving certificates from the
  ConfigMap `netmeter.kubeletCAConfigMap` (key `ca.crt`; default
  `kube-root-ca.crt`, which Kubernetes publishes to every namespace and which
  on RKE2 and k3s is the kubelet's CA). The certificate is checked, there is no
  option to skip that. Where the kubelet is signed by another CA (kind,
  kubeadm), name your own ConfigMap;
- lets the pod's egress policy reach TCP 10250, and on a cluster with Cilium
  adds a CiliumNetworkPolicy naming the node by entity (`host`,
  `remote-node`), which an address rule does not reliably match.

The ConfigMap volume is optional. If it is missing the pod still starts, and
the meter logs why and stays off; creating the ConfigMap later needs a restart
of provisioning. Once running, the CA file is read again whenever it changes,
so a CA rotation needs no restart, and a replacement that cannot be read keeps
the last good one. Redirects are never followed, so the token goes only to the
kubelet.

Counter handling: baselines are kept per pod, a counter that went down counts
its new value, a pod first seen later is judged by its start time, and rates
use the kubelet's own timestamps. After a restart or a leader change one round
only records baselines. Bytes sent between a pod's last reading and its
deletion are not counted. A pod whose counters the kubelet did not report is
skipped, never stored as zero.

A failed read does not disturb the baselines: a round where nothing could be
read is skipped, and when one node fails the pods on it keep their baselines
for the next round (a long outage, more than three rounds, starts over with one
baseline-only round).

## Single host (Docker or Podman)

The same readings come from the engine's container stats through the engine
proxy; no flag is needed. A container
whose engine reports no network counters, or zero in both directions, is
recorded as not measured, never as zero: a rootless Podman network may report
nothing, and a running container that has really moved no byte at all is not a
case worth a number.
