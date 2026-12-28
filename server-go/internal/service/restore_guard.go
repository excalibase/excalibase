package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1395: the lease of a run is a session on the platform database and can be dropped under it. Another
// copy of the platform then takes the project, so nothing is removed, created or opened without looking again.

var (
	// errRunLostMidway is a run that lost its project after its database was removed.
	errRunLostMidway = fmt.Errorf("%w since the database was removed", errRunLost)
	// errDatabaseNotShut is a database that would take writes while it is removed.
	errDatabaseNotShut = errors.New("the database is not closed, so it was not removed")
)

// rowReadLimit bounds one read of the project's row by that check.
var rowReadLimit = leaseTryLimit

// stillHeld says the run may go on: its own lease is still held, and the row is as the run left it.
func (r *InPlaceRestore) stillHeld(ctx context.Context, inst *domain.DatabaseInstance) error {
	// A lease once lost does not come back.
	if !ownLeaseAlive(ctx) {
		return errors.Join(errRunLost, storage.ErrProjectStatusChanged)
	}
	seen := *inst
	return answerWithin(ctx, rowReadLimit, errors.Join(errRunLost, context.DeadlineExceeded),
		func(context.Context) error { return r.stillOurs(&seen) })
}

// runGuardKey carries the check of the running restore to the cluster it replaces.
type runGuardKey struct{}

// withRunGuard gives a replace its check. A row the platform database cannot give is read again, so that a
// moment without it does not leave a project without its database.
func (r *InPlaceRestore) withRunGuard(ctx context.Context, inst *domain.DatabaseInstance) context.Context {
	return context.WithValue(ctx, runGuardKey{}, func(ctx context.Context) error {
		return r.retried(inst.ProjectID, func() error { return r.stillHeld(ctx, inst) })
	})
}

// inRun says ctx is a restore's replace, which removes only a database it holds closed.
func inRun(ctx context.Context) bool {
	_, ok := ctx.Value(runGuardKey{}).(func(context.Context) error)
	return ok
}

// mayGoOn asks the running restore; outside one there is nothing to ask.
func mayGoOn(ctx context.Context) error {
	if check, ok := ctx.Value(runGuardKey{}).(func(context.Context) error); ok {
		return check(ctx)
	}
	return nil
}

// mayGoOnRemoved is mayGoOn once the database is gone.
func mayGoOnRemoved(ctx context.Context) error {
	if err := mayGoOn(ctx); err != nil {
		return errors.Join(errRunLostMidway, err)
	}
	return nil
}

// shutCluster is how a removal knows that a kind of cluster takes no customer's write.
type shutCluster struct {
	gvr  schema.GroupVersionResource
	shut func(*unstructured.Unstructured) bool
	// takesWrites asks the database itself, where it can be opened before its cluster says so; nil where not.
	takesWrites func(context.Context) bool
}

var (
	// Shut since it was made, or stopped by a restore with no copy of the platform having begun to open it since.
	shutMySQL = shutCluster{gvr: k8s.MOCOClusterGVR, shut: func(live *unstructured.Unstructured) bool {
		return k8s.ShutForRestore(live) || k8s.RestoreStoppedWrites(live) && !k8s.WritesReopening(live)
	}}
	// Postgres and DocumentDB: closed by this restore, or rebuilt by one and admitted to nobody.
	shutCNPG = shutCluster{gvr: k8s.CNPGClusterGVR, shut: func(live *unstructured.Unstructured) bool {
		_, closed := k8s.WithoutRestoreClosed(live)
		_, held := k8s.WithoutUnmatchedHold(live)
		return closed || held
	}}
)

// deleteShut removes the cluster only as it was read: shut, and with the run still holding the project. A
// write since then, an opening among them, refuses the delete and everything is looked at again. A cluster that
// was shut since it was made opens only through the cluster, so its database is not asked.
func deleteShut(ctx context.Context, kube k8s.KubeClient, kind shutCluster, namespace, name string) error {
	var err error
	for range clusterWriteAttempts {
		var live *unstructured.Unstructured
		live, err = readCluster(ctx, kube, kind.gvr, namespace, name)
		if err != nil || live == nil {
			return err
		}
		standing := inRun(ctx) && live.GetDeletionTimestamp() == nil
		if standing && kind.takesWrites != nil && !k8s.ShutForRestore(live) && kind.takesWrites(ctx) {
			return errDatabaseNotShut
		}
		if err = mayGoOn(ctx); err != nil {
			return err
		}
		if standing && !kind.shut(live) {
			return errDatabaseNotShut
		}
		if err = kube.DeleteCRDUnchanged(ctx, kind.gvr, namespace, live); !apierrors.IsConflict(err) {
			return err
		}
		log.Printf("in-place restore: cluster %s was written while it was being removed; reading it again", name)
	}
	return err
}

// openingWriteLimit bounds the tries of the one write that opens a rebuilt database, openingTryLimit each try.
const (
	openingWriteLimit = 2 * time.Minute
	openingTryLimit   = 15 * time.Second
)

// letIn sends the write that opens a rebuilt database until it lands, for a limited time. It reads the cluster
// each time, so a write that landed without its answer is not sent again. See sendOpening.
func (a *MySQLBackupAdapter) letIn(ctx context.Context, inst *domain.DatabaseInstance, open clusterRewrite) error {
	sent := false
	var last error
	poller := a.poller
	poller.Timeout = min(poller.Timeout, openingWriteLimit)
	err := poller.WaitUntilReady(ctx, "the write that opens the rebuilt database", func(ctx context.Context) (bool, error) {
		if err := mayGoOnRemoved(ctx); err != nil {
			return false, err
		}
		tryCtx, cancel := context.WithTimeout(ctx, openingTryLimit)
		defer cancel()
		last = a.rewriteMySQLCluster(tryCtx, inst, func(live *unstructured.Unstructured) (*unstructured.Unstructured, bool) {
			opened, differs := open(live)
			sent = sent || differs
			return opened, differs
		})
		if last != nil {
			log.Printf("in-place restore %s: open the rebuilt database: %v", inst.ProjectID, last)
		}
		// Nothing was sent: the copy from before the restore can still be put back.
		if last != nil && !sent {
			return false, last
		}
		return last == nil, nil
	})
	switch {
	case err == nil || !sent:
		return err
	case errors.Is(err, errRunLost) || !a.readsShut(ctx, inst):
		return fmt.Errorf(wrappedPair, errOpenedUnfinished, errors.Join(err, last))
	}
	return fmt.Errorf(wrappedPair, errNotLetIn, errors.Join(err, last))
}

// readsShut says the cluster was read and nobody has been let in.
func (a *MySQLBackupAdapter) readsShut(ctx context.Context, inst *domain.DatabaseInstance) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), openingTryLimit)
	defer cancel()
	cluster, err := readCluster(ctx, a.kube, k8s.MOCOClusterGVR, inst.Namespace, k8s.MySQLClusterName(inst.Infra))
	return err == nil && cluster != nil && k8s.ShutForRestore(cluster)
}
