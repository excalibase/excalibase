package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// SetAppDatabases lets an app's fence open every database of its project container (EXC-946); nil keeps
// every app to its project's own namespace.
func (s *AppDeployService) SetAppDatabases(databases *AppDatabases) { s.databases = databases }

// baseRender is the operator's render options for an app of projectID, with the container whose databases
// its fence opens. A container that cannot be read fails the render rather than guess a fence.
func (s *AppDeployService) baseRender(ctx context.Context, projectID string) (k8s.AppRenderOptions, error) {
	render := s.render
	if s.databases == nil {
		return render, nil
	}
	containerID, err := s.databases.ContainerOf(ctx, projectID)
	if err != nil {
		return render, err
	}
	render.ContainerID = containerID
	return render, nil
}

// namespaceFor is the namespace the project's apps run in: its first database's.
func (s *AppDeployService) namespaceFor(projectID string) (string, error) {
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return "", fmt.Errorf(lookUpNamespaceFormat, err)
	}
	if inst == nil || inst.Namespace == "" {
		return "", errNoAppNamespace
	}
	return inst.Namespace, nil
}

// SetNamespaceProber lets a teardown tell a namespace that is gone from one it may not read. Without one, no namespace
// is ever confirmed gone and every call into it keeps its own error.
func (s *AppDeployService) SetNamespaceProber(prober k8s.NamespaceProber) { s.namespaces = prober }

// namespaceForTeardown is namespaceFor for what removes or stops a project's workloads: a namespace the API server
// confirms gone holds none, and provisioning's rights in it went with it, so every call into it answers Forbidden. It
// reports errNoAppNamespace for it, as for a project that never had one. Anything short of that confirmation (forbidden,
// a timeout, a namespace still Terminating) leaves the namespace as it was and the caller's own error stands.
func (s *AppDeployService) namespaceForTeardown(ctx context.Context, projectID string) (string, error) {
	namespace, err := s.namespaceFor(projectID)
	if err != nil {
		return "", err
	}
	if k8s.NamespaceGone(ctx, s.namespaces, namespace) {
		return "", errNoAppNamespace
	}
	return namespace, nil
}
