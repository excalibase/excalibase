package service

import (
	"context"
	"errors"
	"fmt"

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
