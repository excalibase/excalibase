package k8s

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// NamespaceProber is the one question every teardown and loop asks about a project's namespace.
type NamespaceProber interface {
	NamespaceExists(ctx context.Context, name string) (bool, error)
}

// NamespaceGone is the one answer to "is this namespace confirmed gone": true only when the API server says the
// namespace object itself does not exist (NotFound). Provisioning's rights live inside each project namespace, so once
// it is removed every call into it answers Forbidden, never NotFound, and a caller cannot tell "gone" from "not
// allowed" by that call. This asks the namespace itself, which provisioning may always read. Forbidden, a timeout,
// any other failure and a namespace still Terminating (its object exists, and so does what it holds) are all
// "not confirmed": the caller keeps its error and retries.
func NamespaceGone(ctx context.Context, probe NamespaceProber, namespace string) bool {
	if probe == nil || namespace == "" {
		return false
	}
	exists, err := probe.NamespaceExists(ctx, namespace)
	return err == nil && !exists
}

// DeletedProjectNamespaceGone says whether a background loop leaves the project alone: nothing is serving from it and
// its namespace is confirmed gone, so every call into the namespace can only fail. Two kinds of row qualify: one whose
// removal has begun, and one whose build failed (a failed or interrupted build removes what it made, the namespace
// included, and keeps the row so the failure can be read). A live project that lost its namespace is a real fault and
// is not covered: its errors stay visible.
func DeletedProjectNamespaceGone(ctx context.Context, probe NamespaceProber, inst *domain.DatabaseInstance) bool {
	return inst != nil && (domain.IsDeletionStatus(inst.Status) || inst.Status == string(domain.StageFailed)) &&
		NamespaceGone(ctx, probe, inst.Namespace)
}
