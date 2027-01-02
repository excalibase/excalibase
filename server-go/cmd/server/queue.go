package main

import (
	"context"
	"errors"
	"fmt"
	"log"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// queueWatchLockID elects the server that tells staff about the queue.
const queueWatchLockID int64 = 0x6168_0acb_1479_0b03

// queueRoutes are the kinds of work that are on the queue. A kind joins with its steps here and its click in one change.
func queueRoutes() map[string]duework.Route { return map[string]duework.Route{} }

// queueParts is what the queue takes from the rest of the server.
type queueParts struct {
	claimer   service.ProjectOperationClaimer
	publisher *service.PolicyChangePublisher
	kube      k8s.KubeClient
	vault     vaultclient.VaultClient
	provSvc   *service.ProvisioningService
	deps      *handlerDeps
}

// startQueue runs the queue, its watch and its page on every server; there is no switch. It returns the stop.
func startQueue(cfg config.AppConfig, sqlStore storage.PlatformStore, p queueParts) func() {
	pg, ok := sqlStore.(*pgstore.Store)
	claimer, wired := p.claimer.(*service.OpenJobClaimer)
	if !ok || !wired {
		return func() { /* a store without the table: a test's */ }
	}
	cluster := clusterClientOf(cfg, p.kube)
	gate := queueGate(cfg, pg, cluster)
	console := pgstore.NewAdminConsole(pg.DB())
	lane, stop := startRoutes(claimer, pg, gate, queueRoutes(), oursOf(cluster, p.vault, p.provSvc), console.OrgOwnerSuspended)
	ring := func(projectID string) { lane.Wake(projectID); p.publisher.RingWork(projectID) }
	if err := p.publisher.HearWork(lane.Wake); err != nil {
		log.Printf("WARN: the queue hears no messages and looks at its table every %s: %s", routePoll, logsafe.Note(err.Error()))
	}
	p.deps.adminQueueHandler = handler.NewAdminQueueHandler(queueStaff{Store: pg, gate: gate, lease: claimer.Inner}, sqlStore, ring)
	watch := &service.QueueWatch{Table: pg, Older: gate.Older, Alerts: p.deps.alerts, Leader: service.NewLeadership(leaderLock(sqlStore, queueWatchLockID)),
		Notifier: adminAlertNotifier(cfg, sqlStore, p.deps.emailSender, p.deps.alerts)}
	ctx, cancel := context.WithCancel(context.Background())
	watched := make(chan struct{})
	go func() { defer close(watched); watch.Run(ctx) }()
	return func() { cancel(); <-watched; stop() }
}

// clusterClientOf is the client the note outside is kept with; nil on a single host. Another client in a cluster would let each
// server keep a note of its own, so the server does not start with one.
func clusterClientOf(cfg config.AppConfig, kube k8s.KubeClient) *k8s.Client {
	if kube == nil || cfg.ProvisionerMode == singleHostMode {
		return nil
	}
	client, ok := kube.(*k8s.Client)
	if !ok {
		log.Fatalf("the queue cannot keep its note in the cluster with a %T", kube)
	}
	return client
}

// queueStaff is the queue as its page uses it.
type queueStaff struct {
	*pgstore.Store
	gate  *duework.Gate
	lease service.ProjectOperationClaimer
}

// HoldRoute also says "still running" when anybody has the project's lease: a delete of today's way that began before the hold
// goes on to its end, and staff must not read that the project is safe.
func (q queueStaff) HoldRoute(ctx context.Context, projectID string) (found, running bool, err error) {
	found, running, err = q.Store.HoldRoute(ctx, projectID)
	if err != nil || !found || running {
		return found, running, err
	}
	release, free, err := q.lease.Claim(ctx, projectID, service.OperationQueue)
	if err != nil || !free {
		return true, true, nil // not known is told as "still running"; the hold itself stands
	}
	release()
	return true, false, nil
}

// Accept writes the note outside after the table: without the note the queue stops again at its next look.
func (q queueStaff) Accept(ctx context.Context, seen storage.QueueBefore) (bool, error) {
	accepted, err := q.AcceptRoutes(ctx, seen)
	if err != nil || !accepted {
		return false, err
	}
	return true, q.gate.NoteAccepted(ctx)
}

// oursOf are the questions the queue asks after a step failed: is it a service of ours that is away?
func oursOf(cluster *k8s.Client, vault vaultclient.VaultClient, backups service.BackupStorageSource) []func(context.Context) error {
	var ours []func(context.Context) error
	if cluster != nil {
		ours = append(ours, clusterAnswers(cluster.Clientset()))
	}
	if vault != nil {
		ours = append(ours, vaultAnswers(vault))
	}
	return append(ours, backupStoreAnswers(backups.BackupStorage, service.AWSObjectDeleterFactory(backupUsePathStyle())))
}

func clusterAnswers(client kubernetes.Interface) func(context.Context) error {
	return func(ctx context.Context) error {
		_, err := client.CoreV1().Namespaces().Get(ctx, "default", metav1.GetOptions{})
		if err == nil || apierrors.IsNotFound(err) || apierrors.IsForbidden(err) {
			return nil
		}
		return fmt.Errorf("the cluster: %w", err)
	}
}

func vaultAnswers(vault interface{ Sealed() bool }) func(context.Context) error {
	return func(ctx context.Context) error {
		sealed := make(chan bool, 1)
		go func() { sealed <- vault.Sealed() }() // it has a limit of its own and takes no context
		select {
		case <-ctx.Done():
			return fmt.Errorf("the vault: %w", ctx.Err())
		case shut := <-sealed:
			if shut {
				return errors.New("the vault is sealed or does not answer")
			}
			return nil
		}
	}
}

func backupStoreAnswers(target func() (*domain.S3Credentials, bool), open service.ObjectDeleterFactory) func(context.Context) error {
	return func(ctx context.Context) error {
		creds, configured := target()
		if !configured {
			return nil
		}
		store, err := open(ctx, creds)
		if err == nil {
			_, _, err = store.ListKeys(ctx, creds.Bucket, "", "", 1)
		}
		if err != nil {
			return fmt.Errorf("the object storage: %w", err)
		}
		return nil
	}
}

// removalGateOf is the gate of whoever removes by our rows; every sweep gets the provisioning service's.
func removalGateOf(owner any) service.RemovalGate {
	if gated, ok := owner.(interface{ RemovalGate() service.RemovalGate }); ok {
		return gated.RemovalGate()
	}
	return nil
}
