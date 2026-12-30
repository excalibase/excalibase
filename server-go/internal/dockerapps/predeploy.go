package dockerapps

// A pre-deploy command, a failed deploy's log and its rollback on a single
// host (EXC-907), as the cluster does them: the same rendered workload, the
// same sandbox, limits and network.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	componentPreDeploy = "app-predeploy"
	// preDeployLeftGrace is how long past its limit a one-off container is presumed alive.
	preDeployLeftGrace = 2 * time.Minute
	// maxPreDeployRead bounds what one run's log may read from the engine.
	maxPreDeployRead = 256 * 1024
)

// RunPreDeploy runs the command in one container of the new image on the
// project's network, under the app's sandbox and limits but not its name, and
// removes the container whatever happened.
func (r *Runtime) RunPreDeploy(ctx context.Context, namespace string, workload *k8s.AppWorkload, timeout time.Duration) (k8s.PreDeployResult, error) {
	spec, err := specFromWorkload(workload)
	if err != nil {
		return k8s.PreDeployResult{}, err
	}
	if spec.Preview {
		return k8s.PreDeployResult{}, errors.New("a preview runs no pre-deploy command: it is never put beside the project's database")
	}
	if err := r.requireProject(namespace, spec.Project); err != nil {
		return k8s.PreDeployResult{}, err
	}
	if err := r.ensureProjectNetwork(ctx, spec.Project, namespace, spec.Port != 0); err != nil {
		return k8s.PreDeployResult{}, err
	}
	if spec.Userns, err = r.appUserns(ctx, spec.Project, spec.AppID); err != nil {
		return k8s.PreDeployResult{}, err
	}
	if spec, err = r.imageToRun(ctx, spec); err != nil {
		// The service words a failure by its reason, as the cluster's kubelet names it (EXC-1386).
		reason := "RunContainerError: "
		if errors.Is(err, k8s.ErrAppImagePull) {
			reason = "ErrImagePull: "
		}
		return k8s.PreDeployResult{Failure: reason + err.Error()}, nil
	}
	id, err := r.createPreDeploy(ctx, spec, timeout)
	if err != nil {
		return k8s.PreDeployResult{}, err
	}
	defer func() { _ = r.remove(context.WithoutCancel(ctx), id) }()
	return r.awaitPreDeploy(ctx, id, timeout)
}

func (r *Runtime) createPreDeploy(ctx context.Context, spec containerSpec, limit time.Duration) (string, error) {
	edgeCA, err := r.edgeCA(ctx)
	if err != nil {
		return "", err
	}
	labels := map[string]string{
		labelManaged: "true", labelComponent: componentPreDeploy, labelProject: spec.Project, labelApp: spec.AppID,
		labelAppName: spec.AppName, labelDeploy: spec.DeployID,
		labelPreDeployLimit: strconv.Itoa(int(limit / time.Second)),
	}
	if err := r.refuseBuiltByName(spec.Image); err != nil {
		return "", err
	}
	config := &container.Config{Image: spec.Image, Env: withEdgeCA(spec.Env, edgeCA), Labels: withUsernsLabel(labels, spec.Userns)}
	if len(spec.Args) > 0 {
		config.Cmd = spec.Args
	}
	imageVolumes, err := r.imageVolumes(ctx, spec.Image)
	if err != nil {
		return "", err
	}
	host, err := r.hostConfig(spec, "", imageVolumes)
	if err != nil {
		return "", err
	}
	// Run once and never come back; nothing reads the probe, and the disk stays with the serving copy.
	host.RestartPolicy = container.RestartPolicy{Name: container.RestartPolicyDisabled}
	host.Mounts, host.Binds = nil, nil
	// No alias: the siblings reach the app by its name, and this is not the app.
	endpoints := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{r.networkName(spec.Project): {}}}
	name := appContainerName(spec.Project, spec.AppID, "predeploy-"+spec.DeployID, 0)
	created, err := r.engine.ContainerCreate(ctx, config, host, endpoints, nil, name)
	if err != nil {
		return "", fmt.Errorf("create %s: %w", name, err)
	}
	return created.ID, nil
}

func (r *Runtime) awaitPreDeploy(ctx context.Context, id string, timeout time.Duration) (k8s.PreDeployResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	results, failures := r.engine.ContainerWait(runCtx, id, container.WaitConditionNextExit)
	if err := r.engine.ContainerStart(runCtx, id, container.StartOptions{}); err != nil {
		return k8s.PreDeployResult{}, fmt.Errorf("start the pre-deploy command: %w", err)
	}
	var result k8s.PreDeployResult
	select {
	case status := <-results:
		result.ExitCode = int(status.StatusCode)
	case err := <-failures:
		if ctx.Err() != nil {
			return k8s.PreDeployResult{}, ctx.Err()
		}
		return k8s.PreDeployResult{}, fmt.Errorf("wait for the pre-deploy command: %w", err)
	case <-runCtx.Done():
		if ctx.Err() != nil {
			_ = r.stop(context.WithoutCancel(ctx), id)
			return k8s.PreDeployResult{}, ctx.Err()
		}
		result.TimedOut = true
		_ = r.stop(context.WithoutCancel(ctx), id)
	}
	result.Output = r.preDeployOutput(context.WithoutCancel(ctx), id)
	return result, nil
}

// preDeployOutput is the end of what the command printed; a log that cannot be read is no output.
func (r *Runtime) preDeployOutput(ctx context.Context, id string) string {
	text, err := r.logText(ctx, id, apphost.MaxPreDeployOutputLines)
	if err != nil {
		return ""
	}
	return text
}

// logText reads the last lines of a container's stdout and stderr.
func (r *Runtime) logText(ctx context.Context, id string, lines int) (string, error) {
	stream, err := r.engine.ContainerLogs(ctx, id, container.LogsOptions{ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(lines)})
	if err != nil {
		return "", err
	}
	defer stream.Close()
	var out bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &out, io.LimitReader(stream, maxPreDeployRead)); err != nil {
		return "", err
	}
	return out.String(), nil
}

// DeployLogTail is the end of the log of the containers one deploy started.
func (r *Runtime) DeployLogTail(ctx context.Context, namespace, appID, _, deployID string, lines int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, appLogReadTimeout)
	defer cancel()
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return "", err
	}
	list, err := r.listApps(ctx, labelProject, project, labelApp, appID, labelDeploy, deployID)
	if err != nil {
		return "", err
	}
	slices.SortFunc(list, func(a, b container.Summary) int { return strings.Compare(nameOf(a), nameOf(b)) })
	var out []string
	for _, summary := range list {
		text, err := r.logText(ctx, summary.ID, lines)
		if err != nil {
			return "", fmt.Errorf("read logs of %s: %w", nameOf(summary), err)
		}
		for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
			if line != "" {
				out = append(out, k8s.CopyLabel(nameOf(summary))+": "+line)
			}
		}
	}
	return strings.Join(out, "\n"), nil
}

// RollBackAppWorkload removes the containers of the failed deploy and makes the
// previous one the app's again. Its containers that still run are not touched;
// an app with a disk, whose old containers were stopped to start the new,
// starts them again from the rendered workload. The restored deploy is left
// rolling out, and the caller waits for it with WaitForAppRollout, outside any lease.
func (r *Runtime) RollBackAppWorkload(ctx context.Context, namespace, failedDeployID string, restore *k8s.AppWorkload) error {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return err
	}
	failed, err := r.listApps(ctx, labelProject, project, labelDeploy, failedDeployID)
	if err != nil {
		return err
	}
	if restore == nil {
		if err := r.retire(ctx, failed); err != nil {
			return err
		}
		return r.clearPending(project, failedDeployID, nil)
	}
	spec, err := specFromWorkload(restore)
	if err != nil {
		return err
	}
	if !spec.Recreate && r.stillServing(ctx, spec) {
		if err := r.retire(ctx, failed); err != nil {
			return err
		}
		return r.clearPending(project, failedDeployID, &spec)
	}
	return r.ApplyAppWorkload(ctx, namespace, restore)
}

// stillServing is true when every container of the deploy is still up.
func (r *Runtime) stillServing(ctx context.Context, spec containerSpec) bool {
	list, err := r.listApps(ctx, labelApp, spec.AppID, labelDeploy, spec.DeployID)
	return err == nil && len(list) >= spec.Replicas && spec.Replicas > 0 && !slices.ContainsFunc(list, func(c container.Summary) bool { return !isUp(c) })
}

// clearPending ends the rollout of the failed deploy in the app's record. When
// restored is the deploy that keeps serving, the record goes back to its name,
// port and host, so the edge and a resume do not follow the failed deploy, and
// that deploy is the one now rolling out, for WaitForAppRollout to settle.
func (r *Runtime) clearPending(project, failedDeployID string, restored *containerSpec) error {
	records, err := r.projectRecords(project)
	if err != nil {
		return err
	}
	host, err := r.restoredHost(restored)
	if err != nil {
		return err
	}
	for _, record := range records {
		if record.Pending != nil && record.Pending.Deploy == failedDeployID {
			return r.updateRecord(project, record.AppID, settleRecord(failedDeployID, restored, host))
		}
	}
	return nil
}

// restoredHost is the public host of the deploy that keeps serving; "" for an internal one or none.
func (r *Runtime) restoredHost(restored *containerSpec) (string, error) {
	if restored == nil || restored.Port == 0 {
		return "", nil
	}
	return r.opts.Route.Hostname(restored.AppName, restored.Project)
}

func settleRecord(failedDeployID string, restored *containerSpec, host string) func(*appRecord) error {
	return func(rec *appRecord) error {
		if rec.Pending == nil || rec.Pending.Deploy != failedDeployID {
			return nil
		}
		rec.Pending = nil
		if restored != nil {
			rec.Deploy, rec.AppName, rec.Port, rec.Host = restored.DeployID, restored.AppName, restored.Port, host
			rec.Pending = &pendingDeploy{Deploy: restored.DeployID, Replicas: restored.Replicas}
		}
		return nil
	}
}

// listPreDeploys lists the one-off pre-deploy containers matching the label pairs.
func (r *Runtime) listPreDeploys(ctx context.Context, pairs ...string) ([]container.Summary, error) {
	pairs = append([]string{labelComponent, componentPreDeploy}, pairs...)
	list, err := r.engine.ContainerList(ctx, container.ListOptions{All: true, Filters: labelFilter(pairs...)})
	if err != nil {
		return nil, fmt.Errorf("list pre-deploy containers: %w", err)
	}
	return list, nil
}

// sweepPreDeploys removes the one-off containers a control plane that died mid-run
// left behind: the ones past their own limit and the grace, which no run can still own.
func (r *Runtime) sweepPreDeploys(ctx context.Context) error {
	list, err := r.listPreDeploys(ctx)
	if err != nil {
		return err
	}
	var stale []container.Summary
	for _, one := range list {
		limit := apphost.MaxPreDeployTimeout
		if seconds, err := strconv.Atoi(one.Labels[labelPreDeployLimit]); err == nil && seconds > 0 {
			limit = time.Duration(seconds) * time.Second
		}
		if time.Since(time.Unix(one.Created, 0)) > limit+preDeployLeftGrace {
			stale = append(stale, one)
		}
	}
	return r.retire(ctx, stale)
}
