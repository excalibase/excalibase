package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// EXC-1213: what both engines do around the one step of an in-place restore
// that destroys data.

// notReplaced marks a failure that left the old database where it was.
type expendableLastWALKey struct{}

// withExpendableLastWAL marks a replace of a database whose newest WAL may be given up: one with nothing to
// keep, or the one a failed restore built, on the way back.
func withExpendableLastWAL(ctx context.Context) context.Context {
	return context.WithValue(ctx, expendableLastWALKey{}, true)
}

func lastWALExpendable(ctx context.Context) bool {
	expendable, _ := ctx.Value(expendableLastWALKey{}).(bool)
	return expendable
}

func notReplaced(err error) error { return fmt.Errorf(wrappedPair, ErrDatabaseNotReplaced, err) }

// ErrDatabaseUnverified is a failed replace after which the database could not
// be read: it may or may not still be there.
var ErrDatabaseUnverified = errors.New("the database could not be checked")

// inPlaceRemovalLimit bounds removing a database and reading back what a
// failed removal did. It runs apart from the caller's context: a removal left
// half-asked would be answered by nobody.
const inPlaceRemovalLimit = 10 * time.Minute

func removalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), inPlaceRemovalLimit)
}

func unverified(errs ...error) error {
	return fmt.Errorf(wrappedPair, ErrDatabaseUnverified, errors.Join(errs...))
}

// readCluster is the cluster's object; nil with no error means the cluster
// answered that there is none.
func readCluster(ctx context.Context, kube k8s.KubeClient, gvr schema.GroupVersionResource, namespace, name string) (*unstructured.Unstructured, error) {
	exists, err := kube.CRDExists(ctx, gvr, namespace, name)
	if err != nil || !exists {
		return nil, err
	}
	return kube.GetCRD(ctx, gvr, namespace, name)
}

func clusterIdentityOf(ctx context.Context, kube k8s.KubeClient, gvr schema.GroupVersionResource, namespace, name string) (string, bool, error) {
	live, err := readCluster(ctx, kube, gvr, namespace, name)
	if err != nil || live == nil || live.GetDeletionTimestamp() != nil {
		return "", false, err
	}
	return string(live.GetUID()), true, nil
}

// deleteCluster returns nil only when the delete took hold. A delete call that
// failed may have been carried out, so the cluster is read back: still there
// is "not replaced", unreadable is unverified, gone or going is done.
func deleteCluster(ctx context.Context, kube k8s.KubeClient, poller provisioner.Poller, gvr schema.GroupVersionResource, namespace, name string) error {
	remove := func(ctx context.Context) error { return kube.DeleteCRD(ctx, gvr, namespace, name) }
	return deleteClusterBy(ctx, kube, poller, gvr, namespace, name, remove)
}

// deleteClusterBy is deleteCluster with the delete an engine asks for.
func deleteClusterBy(ctx context.Context, kube k8s.KubeClient, poller provisioner.Poller, gvr schema.GroupVersionResource, namespace, name string,
	remove func(context.Context) error) error {
	ctx, cancel := removalContext(ctx)
	defer cancel()
	deleteErr := remove(ctx)
	if deleteErr == nil {
		return nil
	}
	// Nothing was asked of the cluster, whoever has removed it since.
	if errors.Is(deleteErr, errRunLost) || errors.Is(deleteErr, errDatabaseNotShut) {
		return notReplaced(deleteErr)
	}
	standing := false
	readErr := poller.WaitUntilReady(ctx, "cluster "+name+" read back", func(ctx context.Context) (bool, error) {
		_, found, err := clusterIdentityOf(ctx, kube, gvr, namespace, name)
		standing = found
		return err == nil, nil
	})
	cause := fmt.Errorf("delete the project's cluster: %w", deleteErr)
	switch {
	case readErr != nil:
		return unverified(cause, readErr)
	case standing:
		return notReplaced(cause)
	}
	return nil
}

// replacementTemplate is the definition the replacement is built from: the live
// cluster, saved now, so that a change made to it since an earlier replace is
// kept (EXC-1219). The saved one is used when no cluster is left to read: none,
// or one that is going.
func replacementTemplate(ctx context.Context, kube k8s.KubeClient, gvr schema.GroupVersionResource, inst *domain.DatabaseInstance, name string) (*unstructured.Unstructured, error) {
	secretName := inPlaceTemplateSecret(inst.Infra)
	saved, err := savedTemplate(ctx, kube, inst.Namespace, secretName)
	if err != nil {
		return nil, err
	}
	live, err := readCluster(ctx, kube, gvr, inst.Namespace, name)
	if err != nil {
		return nil, fmt.Errorf("read the project's cluster: %w", err)
	}
	if saved != nil && (live == nil || live.GetDeletionTimestamp() != nil) {
		return saved, nil
	}
	if live == nil {
		return nil, ErrInPlaceNothingToRebuild
	}
	raw, err := json.Marshal(live.Object)
	if err != nil {
		return nil, fmt.Errorf("save the cluster definition: %w", err)
	}
	write := kube.CreateSecret
	if saved != nil {
		write = kube.UpdateSecret
	}
	if err := write(ctx, inst.Namespace, secretName, map[string][]byte{inPlaceTemplateKey: raw}); err != nil {
		return nil, fmt.Errorf("save the cluster definition: %w", err)
	}
	return live, nil
}

// savedTemplate is nil when no replace left one.
func savedTemplate(ctx context.Context, kube k8s.KubeClient, namespace, name string) (*unstructured.Unstructured, error) {
	saved, err := kube.GetSecret(ctx, namespace, name)
	if apierrors.IsNotFound(err) || (err == nil && len(saved[inPlaceTemplateKey]) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the saved cluster definition: %w", err)
	}
	template := &unstructured.Unstructured{}
	if err := template.UnmarshalJSON(saved[inPlaceTemplateKey]); err != nil {
		return nil, fmt.Errorf("read the saved cluster definition: %w", err)
	}
	return template, nil
}

// RestoreLastWALNotStored is a restore that left a database alone because its latest changes are in no backup.
const RestoreLastWALNotStored = "The restore did not start, and nothing was changed: the latest changes of this " +
	"database could not be saved to its backups, so replacing it would have lost them. To get data back, restore " +
	"into a new project instead: that works for a moment that is already in the backups."

// notStartedWords is what the customer reads of a replace that changed nothing.
func notStartedWords(cause error) string {
	if errors.Is(cause, ErrWALNotArchived) {
		return RestoreLastWALNotStored
	}
	// A target refused at the second look: its words say what can be restored.
	var refused *RestoreTargetError
	if errors.As(cause, &refused) {
		return refused.Message
	}
	return RestoreNotStarted
}

// replacingWith marks a replace with no safety backup: there was nothing to keep.
func replacingWith(ctx context.Context, safety *safetyBackup) context.Context {
	if safety == nil {
		return withExpendableLastWAL(ctx)
	}
	return ctx
}
