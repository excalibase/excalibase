package dockerapps

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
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
	record, err := r.loadRecord(project, app.ID)
	if err != nil {
		return config.PlanLimits{}, false, fmt.Errorf("read the app's route record: %w", err)
	}
	if record != nil {
		limits.DenyWebSocket = record.DenyWebSocket
	}
	return limits, true, nil
}
