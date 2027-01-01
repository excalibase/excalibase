package main

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/duework"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const (
	routePlaces = 8
	routePerOrg = 5
	routeLease  = 2 * time.Minute
	routePoll   = 2 * time.Second
)

// queueGate compares our database with the note outside: a ConfigMap in our namespace, on a single host a file.
func queueGate(cfg config.AppConfig, store *pgstore.Store, client *k8s.Client) *duework.Gate {
	if cfg.ProvisionerMode == singleHostMode || client == nil {
		return &duework.Gate{Store: store, Witness: &duework.FileNote{Path: filepath.Join(cfg.StoragePath, "queue-note")}}
	}
	return &duework.Gate{Store: store, Witness: k8s.QueueNote{Client: client.Clientset(), Namespace: cfg.PodNamespace, Missing: duework.WitnessMissing}}
}

// openJobClaimer puts the queue's rules before every lease of today's way.
func openJobClaimer(inner service.ProjectOperationClaimer, store *pgstore.Store, gate *duework.Gate) *service.OpenJobClaimer {
	return &service.OpenJobClaimer{Inner: inner, Open: store.OpenRoute, Held: store.HeldRoute, Older: gate.Older}
}

// startRoutes runs the queue on every server, also with no kind on it yet. Without the right to the note nothing could be
// removed any more, so a server without it does not start: the update stops and the old servers go on.
func startRoutes(claimer *service.OpenJobClaimer, store *pgstore.Store, gate *duework.Gate, routes map[string]duework.Route,
	ours []func(context.Context) error, suspended func(context.Context, string) (bool, error)) (*duework.Dispatcher, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	if err := noteRefused(ctx, gate); err != nil {
		log.Fatal(err)
	}
	runner := &duework.Runner{Store: store, Routes: routes, Ours: ours, Suspended: suspended, Lock: service.QueueLock(claimer.Inner)}
	lane := duework.NewRouteDispatcher(duework.Config{Owner: dueWorkOwner(), Lease: routeLease, Concurrency: routePlaces, Limit: routePlaces}, runner,
		storage.RouteClaim{PerOrg: routePerOrg, SecondDeath: 5 * time.Minute, ThirdDeath: time.Hour}, gate.Witness)
	ended := make(chan struct{})
	go func() { defer close(ended); lane.Run(ctx, routePoll) }()
	return lane, func() { cancel(); <-ended }
}

// noteRefused is an error only when the cluster says no: a silent one may answer later, and until then nothing is claimed.
func noteRefused(ctx context.Context, gate *duework.Gate) error {
	ctx, done := context.WithTimeout(ctx, 20*time.Second)
	defer done()
	if err := gate.Open(ctx); apierrors.IsForbidden(err) {
		return fmt.Errorf("the queue may not read or write its note %s: %w", k8s.QueueNoteName, err)
	}
	return nil
}
