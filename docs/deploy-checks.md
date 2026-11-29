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
   - `nothing-to-restore`: this was the first deploy.

## Limits to know

- The command runs without the app's disk (the serving copy holds it, and a volume admits one writer).
- A pre-deploy run that outlives the platform process is failed as interrupted after its limit plus two minutes.
- `spec.report` is stored inside the deploy's `spec` document; no schema migration.
