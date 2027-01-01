package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// AppCopies reads how many copies of the app serve now, and how many its last
// successful deploy asked for. An app never deployed has neither.
func (s *AppDeployService) AppCopies(ctx context.Context, projectID, appID string) (k8s.AppCopies, error) {
	app, err := s.lookupApp(projectID, appID)
	if err != nil {
		return k8s.AppCopies{}, err
	}
	latest, err := s.deploys.GetLastSucceeded(projectID, appID)
	if err != nil || latest == nil {
		return k8s.AppCopies{}, err
	}
	copies := k8s.AppCopies{Deployed: &latest.Config.Replicas}
	namespace, err := s.namespaceFor(projectID)
	if errors.Is(err, errNoAppNamespace) {
		return copies, nil
	}
	if err != nil {
		return copies, err
	}
	deployedName := latest.Spec.AppName
	if deployedName == "" {
		deployedName = app.Name
	}
	name, err := s.liveWorkloadName(ctx, app, deployedName, namespace)
	if err != nil {
		return copies, fmt.Errorf("read which copies serve: %w", err)
	}
	// Ready, not available: it counts the copies traffic reaches, so a warm standby is not among them.
	ready, err := s.runtime.AppReadyReplicas(ctx, namespace, name)
	if err != nil {
		return copies, fmt.Errorf("read the running copies: %w", err)
	}
	running := int(ready)
	copies.Running = &running
	return copies, nil
}

// liveWorkloadName names the workload that serves: the one of deployedName, or the second slot's.
func (s *AppDeployService) liveWorkloadName(ctx context.Context, app *apphost.App, deployedName, namespace string) (string, error) {
	// The running copies carry the deployed name; a rename reaches them with the next deploy.
	if deployedName != "" && deployedName != app.Name {
		running := *app
		running.Name = deployedName
		app = &running
	}
	slots, ok := s.runtime.(SlotRuntime)
	if !ok {
		return k8s.AppObjectName(deployedName), nil
	}
	state, err := slots.AppSlotState(ctx, namespace, app)
	if err != nil {
		return "", err
	}
	if state.Live != k8s.SlotGreen {
		return k8s.AppObjectName(deployedName), nil
	}
	return k8s.AppSlotDeploymentName(app.Name, state.Live), nil
}

// AppServedName is the name the app is served under: its present one, or after a rename the earlier one until the next
// deploy. The runtime is asked only when the deploys on record leave that open, so an app never renamed waits for nothing.
func (s *AppDeployService) AppServedName(ctx context.Context, projectID, appID, appName string) (string, error) {
	if other, err := s.deploys.RanUnderOtherName(projectID, appID, appName); err != nil || !other {
		return appName, err
	}
	namespace, err := s.namespaceFor(projectID)
	if errors.Is(err, errNoAppNamespace) {
		return appName, nil
	}
	if err != nil {
		return "", err
	}
	return s.runtime.AppWorkloadName(ctx, namespace, appID, appName)
}
