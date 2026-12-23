package provisioner

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// errNamespaceChoiceConflict refuses a build told both to use the project's namespace and to make a
// database namespace: one of the two callers is wrong, and neither namespace is guessed.
var errNamespaceChoiceConflict = errors.New("a database is built in its project's namespace or in its own, not both")

// addedDatabaseRemover removes one database's resources from a namespace that stays.
type addedDatabaseRemover interface {
	RemoveDatabase(ctx context.Context, namespace, projectID string) error
}

// ensureBuildNamespace gives a build its namespace and registers how a rollback undoes it. A database
// added to a project that has a namespace (EXC-426) checks it is there and never deletes it: a missing
// namespace is a failure, never a reason to create one the project's quota and fence were not set up
// with. A database of a project container (EXC-946) gets a namespace of its own, fenced to the
// container's apps. Every other build makes a project namespace.
func ensureBuildNamespace(ctx context.Context, client k8s.KubeClient, remover addedDatabaseRemover,
	req domain.ProvisioningRequest, namespace string, pc *ProvisionContext) error {
	if req.IntoExistingNamespace {
		if req.ContainerID != "" {
			return pc.Fail(errNamespaceChoiceConflict)
		}
		return useExistingNamespace(ctx, client, remover, req, namespace, pc)
	}
	pc.SetStep("create namespace")
	err := createBuildNamespace(ctx, client, req, namespace)
	// A create that failed may still have made the namespace, so its removal is the build's to prove
	// (EXC-1203). A name already taken is somebody else's and is left alone.
	if !apierrors.IsAlreadyExists(err) {
		pc.RegisterCleanup("delete namespace "+namespace, func(ctx context.Context) error {
			return client.DeleteNamespace(ctx, namespace)
		})
	}
	if err != nil {
		return pc.Fail(fmt.Errorf("create namespace: %w", err))
	}
	return nil
}

func createBuildNamespace(ctx context.Context, client k8s.KubeClient, req domain.ProvisioningRequest, namespace string) error {
	if req.ContainerID != "" {
		return client.CreateDatabaseNamespace(ctx, namespace, req.OrgID, req.ContainerID)
	}
	return client.CreateProjectNamespace(ctx, namespace, req.OrgID)
}

func useExistingNamespace(ctx context.Context, client k8s.KubeClient, remover addedDatabaseRemover,
	req domain.ProvisioningRequest, namespace string, pc *ProvisionContext) error {
	pc.SetStep("find namespace")
	exists, err := client.NamespaceExists(ctx, namespace)
	if err != nil {
		return pc.Fail(fmt.Errorf("find namespace: %w", err))
	}
	if !exists {
		return pc.Fail(fmt.Errorf("the project's namespace %s does not exist", namespace))
	}
	// The namespace holds the project's apps, so a rollback never deletes
	// it: it removes the database's own resources, whichever were made.
	pc.RegisterCleanup("remove database from namespace "+namespace, func(ctx context.Context) error {
		return remover.RemoveDatabase(ctx, namespace, req.ProjectName)
	})
	return nil
}
