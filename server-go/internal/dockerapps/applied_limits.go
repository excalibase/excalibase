package dockerapps

import (
	"context"
	"fmt"
	"time"

	"github.com/docker/docker/api/types/container"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// AppliedLimits are the plan limits the app's containers and route carry now (EXC-899): the cap
// on its containers' labels and the WebSocket rule its route was last written with. False when it
// has no container.
func (r *Runtime) AppliedLimits(ctx context.Context, namespace string, app *apphost.App) (config.PlanLimits, bool, error) {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return config.PlanLimits{}, false, err
	}
	list, err := r.listApps(ctx, labelProject, project, labelApp, app.ID)
	if err != nil {
		return config.PlanLimits{}, false, err
	}
	if len(list) == 0 {
		return config.PlanLimits{}, false, nil
	}
	limits := config.PlanLimits{EgressBitsPerSecond: egressBitsOf(list[0].Labels)}
	for _, summary := range list[1:] {
		if egressBitsOf(summary.Labels) != limits.EgressBitsPerSecond {
			// Replicas under different caps (a change that stopped part way): no plan's cap equals this.
			limits.EgressBitsPerSecond = mixedEgressCaps
			break
		}
	}
	record, err := r.loadRecord(project, app.ID)
	if err != nil {
		return config.PlanLimits{}, false, fmt.Errorf("read the app's route record: %w", err)
	}
	if record != nil {
		limits.DenyWebSocket = record.DenyWebSocket
	}
	return limits, true, nil
}

// mixedEgressCaps is what AppliedLimits reports for replicas that disagree, so the app is reconciled.
const mixedEgressCaps = -1

// appLimitsReadyTimeout bounds the wait for a container restarted under a new cap.
const appLimitsReadyTimeout = 5 * time.Minute

// ApplyAppLimits brings a running app to limits in place, with no deploy of its own (EXC-899): the
// route record is rewritten for the WebSocket rule, and each container whose cap differs is
// restarted from its own spec with the new label, one at a time (a container's labels cannot change
// while it lives, and an app with a disk cannot run two). Nothing is pulled and no deploy is recorded.
func (r *Runtime) ApplyAppLimits(ctx context.Context, namespace string, app *apphost.App, limits config.PlanLimits, _ k8s.AppRouteOptions) error {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return err
	}
	if limits.EgressBitsPerSecond > 0 && r.opts.EgressLimiterImage == "" {
		return ErrEgressLimiterUnavailable
	}
	list, err := r.listApps(ctx, labelProject, project, labelApp, app.ID)
	if err != nil {
		return err
	}
	err = r.updateRecord(project, app.ID, func(record *appRecord) error {
		record.DenyWebSocket = limits.DenyWebSocket && !app.Internal
		return nil
	})
	if err != nil {
		return fmt.Errorf("rewrite the app's route: %w", err)
	}
	for _, summary := range list {
		if egressBitsOf(summary.Labels) == limits.EgressBitsPerSecond {
			continue
		}
		if err := r.restartUnder(ctx, app, summary, limits.EgressBitsPerSecond); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) restartUnder(ctx context.Context, app *apphost.App, summary container.Summary, bits int64) error {
	wasUp := isUp(summary)
	if wasUp {
		if err := r.stop(ctx, summary.ID); err != nil {
			return err
		}
	}
	id, err := r.recreate(ctx, summary.ID, func(spec *containerSpec) { spec.EgressBitsPerSecond = bits })
	if err != nil {
		return err
	}
	if !wasUp {
		return nil
	}
	if err := r.start(ctx, []string{id}); err != nil {
		return err
	}
	return r.waitReady(ctx, app.Name, []string{id}, appLimitsReadyTimeout)
}

// LiveAppDeploy is the deploy the app's containers run: the route record's, else the newest container's.
func (r *Runtime) LiveAppDeploy(ctx context.Context, namespace string, app *apphost.App) (string, error) {
	project, err := r.opts.Projects.ProjectOf(namespace)
	if err != nil {
		return "", err
	}
	list, err := r.listApps(ctx, labelProject, project, labelApp, app.ID)
	if err != nil || len(list) == 0 {
		return "", err
	}
	return r.lastApplied(list)
}
