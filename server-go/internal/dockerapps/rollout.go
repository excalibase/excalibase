package dockerapps

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/volume"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// ApplyAppWorkload starts the deploy's containers beside the ones serving, as
// a rolling update with one surge does; the route moves only once they are
// ready (WaitForAppRollout). With a disk the old ones stop first, as Recreate.
func (r *Runtime) ApplyAppWorkload(ctx context.Context, namespace string, workload *k8s.AppWorkload) error {
	spec, err := r.prepareSpec(ctx, namespace, workload)
	if err != nil {
		return err
	}
	if !spec.Preview {
		if err := r.recordPending(spec); err != nil {
			return err
		}
	}
	if spec.Replicas > 0 {
		if spec, err = r.imageToRun(ctx, spec); err != nil {
			return err
		}
	}
	existing, err := r.listApps(ctx, labelApp, spec.AppID)
	if err != nil {
		return err
	}
	swapped, err := r.swapIfPrepared(ctx, spec, existing)
	if err != nil || swapped {
		return err
	}
	// A retried apply starts this deploy over; Recreate also clears every other deploy.
	stale := where(existing, func(c container.Summary) bool { return spec.Recreate || c.Labels[labelDeploy] == spec.DeployID })
	if err := r.retire(ctx, stale); err != nil {
		return err
	}
	ids, err := r.createReplicas(ctx, spec)
	if err != nil {
		return err
	}
	return r.start(ctx, ids)
}

// prepareSpec reads the workload and gets the host ready to run it: the project's scope, the limiter, the
// project's network and the app's user range.
func (r *Runtime) prepareSpec(ctx context.Context, namespace string, workload *k8s.AppWorkload) (containerSpec, error) {
	spec, err := specFromWorkload(workload)
	if err != nil {
		return spec, err
	}
	if err := r.requireProject(namespace, spec.Project); err != nil {
		return spec, err
	}
	if err := r.requireLimiter(spec); err != nil {
		return spec, err
	}
	// A preview's record comes first: the sweep takes a preview network no record or container holds.
	if spec.Preview {
		if err := r.recordPending(spec); err != nil {
			return spec, err
		}
	}
	if err := r.ensureAppNetwork(ctx, spec.Project, namespace, spec.Port != 0, spec.Preview); err != nil {
		return spec, err
	}
	spec.Userns, err = r.appUserns(ctx, spec.Project, spec.AppID)
	return spec, err
}

// swapIfPrepared makes the switch with the new containers created first when the deploy asks for it
// and the engine can do it safely; it reports whether it did.
func (r *Runtime) swapIfPrepared(ctx context.Context, spec containerSpec, existing []container.Summary) (bool, error) {
	if !spec.Prepared || !spec.Recreate {
		return false, nil
	}
	createFirst, err := r.canCreateBeforeStop(ctx)
	if err != nil || !createFirst {
		return false, err
	}
	return true, r.swapPrepared(ctx, spec, existing)
}

// swapPrepared is the switch of a disk app with its new containers made first: they are
// created while the old ones still serve, so a container that cannot be made fails the deploy
// before anything stops (a disk app runs one copy, so nothing half-made is left), and the gap is the stop and the start only. At most one container
// runs on the disk at any step: the new ones start after the old are stopped.
func (r *Runtime) swapPrepared(ctx context.Context, spec containerSpec, existing []container.Summary) error {
	retry := where(existing, func(c container.Summary) bool { return c.Labels[labelDeploy] == spec.DeployID })
	if err := r.retire(ctx, retry); err != nil {
		return err
	}
	ids, err := r.createReplicas(ctx, spec)
	if err != nil {
		return err
	}
	earlier := where(existing, func(c container.Summary) bool { return c.Labels[labelDeploy] != spec.DeployID })
	if err := r.retire(ctx, earlier); err != nil {
		return err
	}
	return r.start(ctx, ids)
}

// canCreateBeforeStop is whether a container made while the old one still runs is safe to leave created.
// Podman's restart service starts every container with a restart policy, a created one too
// (`podman start --all --filter restart-policy=unless-stopped` was run to see it), so a reboot between
// the create and the stop of the old would run two writers on the disk. There the old copy stops first,
// as in an unprepared deploy. Docker's daemon restarts only what was running before it went down; that
// is read from its restore code, not run here.
func (r *Runtime) canCreateBeforeStop(ctx context.Context) (bool, error) {
	podman, err := IsPodman(ctx, r.engine)
	if err != nil {
		return false, err
	}
	return !podman, nil
}

func (r *Runtime) createReplicas(ctx context.Context, spec containerSpec) ([]string, error) {
	ids := make([]string, 0, spec.Replicas)
	for replica := range spec.Replicas {
		id, err := r.createAppContainer(ctx, spec, replica)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// PrepareAppSwitch has nothing to do on a single host: ApplyAppWorkload pulls the image before it
// touches any container, and a prepared switch makes the new containers before the old stop.
func (r *Runtime) PrepareAppSwitch(context.Context, string, string, *k8s.AppWorkload, time.Duration) error {
	return nil
}

// requireProject refuses to run one project's app in another's scope.
func (r *Runtime) requireProject(namespace, project string) error {
	owner, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return fmt.Errorf("find the project of %s: %w", namespace, err)
	}
	if owner != project {
		return fmt.Errorf("the workload of project %s cannot run in the scope of project %s", project, owner)
	}
	return nil
}

func (r *Runtime) recordPending(spec containerSpec) error {
	host := ""
	if spec.Port != 0 {
		var err error
		if host, err = r.opts.Route.Hostname(spec.AppName, spec.Project); err != nil {
			return err
		}
	}
	return r.updateRecord(spec.Project, spec.AppID, func(record *appRecord) error {
		record.AppName, record.Port, record.Host, record.Withdrawn = spec.AppName, spec.Port, host, false
		record.Preview = spec.Preview
		record.PreviewDatabase = spec.Preview && spec.PreviewDatabase
		record.Pending = &pendingDeploy{Deploy: spec.DeployID, Replicas: spec.Replicas, EarlyRoute: spec.Prepared && spec.Recreate}
		record.Deploy = spec.DeployID
		record.DenyWebSocket = spec.DenyWebSocket
		return nil
	})
}

// WaitForAppRollout succeeds once every container of the deploy has passed
// its readiness check for MinReady; it then routes to them and retires the
// containers earlier deploys of the same name left.
func (r *Runtime) WaitForAppRollout(ctx context.Context, namespace, name, deployID string, timeout time.Duration) error {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return err
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	watch := newReadiness(ctx, r)
	ran := false
	for {
		record, ids, err := r.deployContainers(waitCtx, project, deployID)
		if err != nil && waitCtx.Err() == nil {
			return err
		}
		ran = ran || record != nil
		if record != nil && len(ids) >= record.Pending.Replicas {
			done, err := r.rolloutStep(ctx, waitCtx, name, record, deployID, watch, ids)
			if done || err != nil {
				return err
			}
		}
		select {
		case <-waitCtx.Done():
			return watch.port.Explain(rolloutTimedOut(ctx, name, ran, timeout))
		case <-time.After(r.opts.PollInterval):
		}
	}
}

// rolloutStep checks a deploy whose containers all exist: done once it is ready and routed, else it may route early.
func (r *Runtime) rolloutStep(ctx, waitCtx context.Context, name string, record *appRecord, deployID string, watch *readiness, ids []string) (bool, error) {
	ready, err := watch.check(waitCtx, ids)
	if err != nil {
		return true, fmt.Errorf("%w: %s %v", k8s.ErrAppRollout, name, err)
	}
	if ready && record.Pending.Slot != "" {
		return true, nil // a blue-green deploy waits for its copies only; FlipAppSlot moves the route
	}
	if ready {
		return true, r.finishRollout(ctx, record, deployID)
	}
	return false, r.routeOnceAnswered(ctx, record, deployID, watch, ids)
}

// routeOnceAnswered moves the route the first time every container of an early-routed deploy has answered.
func (r *Runtime) routeOnceAnswered(ctx context.Context, record *appRecord, deployID string, watch *readiness, ids []string) error {
	if !record.Pending.EarlyRoute || watch.routed || !watch.answered(ids) {
		return nil
	}
	watch.routed = true
	return r.routeEarly(ctx, record, deployID)
}

// routeEarly points the edge at the deploy's containers while the rollout is still being watched.
// Only the route moves: the deploy stays pending, so a copy that does not then stay ready for MinReady
// before the timeout still fails the rollout and is rolled back.
func (r *Runtime) routeEarly(ctx context.Context, rolled *appRecord, deployID string) error {
	list, err := r.listApps(ctx, labelApp, rolled.AppID, labelDeploy, deployID)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(list))
	for _, summary := range list {
		names = append(names, nameOf(summary))
	}
	return r.updateRecord(rolled.Project, rolled.AppID, func(record *appRecord) error {
		if record.Pending != nil && record.Pending.Deploy == deployID {
			record.Serving = names
		}
		return nil
	})
}

// rolloutTimedOut says why the wait ended: the caller gave up, the workload never ran, or it never became ready.
func rolloutTimedOut(ctx context.Context, name string, ran bool, timeout time.Duration) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case !ran:
		return fmt.Errorf("%w: %s never ran this deploy's workload within %s", k8s.ErrAppRollout, name, timeout)
	}
	return fmt.Errorf("%w: %s did not become ready within %s", k8s.ErrAppRollout, name, timeout)
}

// deployContainers finds the app rolling deployID out and its containers.
func (r *Runtime) deployContainers(ctx context.Context, project, deployID string) (*appRecord, []string, error) {
	records, err := r.projectRecords(project)
	if err != nil {
		return nil, nil, err
	}
	for _, record := range records {
		if record.Pending == nil || record.Pending.Deploy != deployID {
			continue
		}
		list, err := r.listApps(ctx, labelDeploy, deployID, labelApp, record.AppID)
		if err != nil {
			return nil, nil, err
		}
		ids := make([]string, 0, len(list))
		for _, summary := range list {
			ids = append(ids, summary.ID)
		}
		return record, ids, nil
	}
	return nil, nil, nil
}

// finishRollout moves the route only while this deploy is still the app's
// newest; a newer deploy applied meanwhile owns the route now.
func (r *Runtime) finishRollout(ctx context.Context, rolled *appRecord, deployID string) error {
	list, err := r.listApps(ctx, labelApp, rolled.AppID)
	if err != nil {
		return err
	}
	current := where(list, func(c container.Summary) bool { return c.Labels[labelDeploy] == deployID })
	names := make([]string, 0, len(current))
	for _, summary := range current {
		names = append(names, nameOf(summary))
	}
	superseded := false
	err = r.updateRecord(rolled.Project, rolled.AppID, func(record *appRecord) error {
		if record.Pending == nil || record.Pending.Deploy != deployID {
			superseded = true
			return nil
		}
		record.Serving, record.Pending = names, nil
		record.LiveSlot, record.Standby = "", nil // what replaces the app leaves one version, in blue
		return nil
	})
	if err != nil || superseded {
		return err
	}
	earlier := where(list, func(c container.Summary) bool {
		return c.Labels[labelDeploy] != deployID && c.Labels[labelAppName] == rolled.AppName
	})
	return r.retire(ctx, earlier)
}

// AppAvailableReplicas counts the app's containers of any deploy that pass their readiness check now.
func (r *Runtime) AppAvailableReplicas(ctx context.Context, namespace, name string) (int32, error) {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return 0, err
	}
	list, err := r.listApps(ctx, labelProject, project, labelAppName, appObjectAppName(name))
	if err != nil {
		return 0, err
	}
	var available int32
	for _, summary := range list {
		probe, ok := probeOf(summary.Labels)
		if summary.State == container.StateRunning && ok && r.probeReady(ctx, summary.ID, probe) {
			available++
		}
	}
	return available, nil
}

// AppReadyReplicas counts the containers the edge routes to that are running: the copies traffic reaches now.
// The route moves when a rollout is done, or earlier for a prepared switch, so this is the window a gap is measured in.
func (r *Runtime) AppReadyReplicas(ctx context.Context, namespace, name string) (int32, error) {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return 0, err
	}
	// The route names the live slot's containers, so either slot's object name asks for the app.
	appName := servingAppName(name)
	records, err := r.projectRecords(project)
	if err != nil {
		return 0, err
	}
	list, err := r.listApps(ctx, labelProject, project, labelAppName, appName)
	if err != nil {
		return 0, err
	}
	var ready int32
	for _, record := range records {
		if record.AppName != appName {
			continue
		}
		for _, summary := range list {
			if summary.State == container.StateRunning && slices.Contains(record.Serving, nameOf(summary)) {
				ready++
			}
		}
	}
	return ready, nil
}

// PruneAppWorkload removes what the app still runs under any name but keepName.
func (r *Runtime) PruneAppWorkload(ctx context.Context, _ string, appID, keepName string, _ time.Duration) error {
	list, err := r.listApps(ctx, labelApp, appID)
	if err != nil {
		return err
	}
	return r.retire(ctx, where(list, func(c container.Summary) bool { return c.Labels[labelAppName] != keepName }))
}

// DeleteAppWorkload takes the route away first, then the containers, then the
// disks once nothing can write to them; the project's network goes with its last app.
func (r *Runtime) DeleteAppWorkload(ctx context.Context, namespace, appID string, _ time.Duration) error {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return err
	}
	if err := r.removeRecord(project, appID); err != nil {
		return err
	}
	list, err := r.listApps(ctx, labelApp, appID)
	if err != nil {
		return err
	}
	oneOffs, err := r.listPreDeploys(ctx, labelApp, appID)
	if err != nil {
		return err
	}
	if err := r.retire(ctx, append(list, oneOffs...)); err != nil {
		return err
	}
	if err := r.removeVolumes(ctx, labelApp, appID); err != nil {
		return err
	}
	return errors.Join(r.removeNetworkIfUnused(ctx, project, namespace), r.removePreviewNetwork(ctx, project, true))
}

// removeVolumes removes the app disks that carry pairs. A volume without an app label is no app's disk: a database's
// data volume carries the project label under the same prefix, and goes with its database (EXC-682).
func (r *Runtime) removeVolumes(ctx context.Context, pairs ...string) error {
	volumes, err := r.engine.VolumeList(ctx, volume.ListOptions{Filters: labelFilter(pairs...)})
	if err != nil {
		return fmt.Errorf("list app disks: %w", err)
	}
	var errs []error
	for _, disk := range volumes.Volumes {
		if !strings.HasPrefix(disk.Name, r.opts.VolumePrefix) || disk.Labels[labelApp] == "" {
			continue
		}
		if err := r.removeDisk(ctx, disk); err != nil {
			errs = append(errs, fmt.Errorf("remove disk %s: %w", disk.Name, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Runtime) removeNetworkIfUnused(ctx context.Context, project, namespace string) error {
	remaining, err := r.listApps(ctx, labelProject, project)
	if err != nil {
		return err
	}
	records, err := r.projectRecords(project)
	if err != nil {
		return err
	}
	// The project's previews run on a network of their own and do not keep this one.
	if len(where(remaining, notAPreview)) > 0 || slices.ContainsFunc(records, func(record *appRecord) bool { return !record.Preview }) {
		return nil
	}
	return r.removeProjectNetwork(ctx, project, namespace)
}
