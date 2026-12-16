// Package warmpool keeps serverless databases warm (EXC-994, epic EXC-992).
//
// A warm database is its own CNPG instance pod, fenced: the instance manager runs and
// the disk is mounted, Postgres is stopped. Waking lifts the fence, so CNPG starts
// Postgres with its own configuration, WAL archiving included, and keeps owning the
// pod. The design and the CNPG source it rests on are in docs/plans/EXC-994-warm-pods.md.
//
// The package holds the pieces that keep that safe: the Attacher that hands a disk to
// one pod, the Fence that lets one writer at a time act on a disk, and the Planner
// that decides how many databases each server keeps warm without taking capacity an
// awake database was sold. It runs when SERVERLESS_WAKER_INGRESS is set (the chart sets it when the cluster has Cilium); there is no flag.
package warmpool
