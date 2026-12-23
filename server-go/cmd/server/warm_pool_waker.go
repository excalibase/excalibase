package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/wakerapi"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

const (
	// sleepPassInterval is how often the leader looks for idle databases.
	sleepPassInterval = time.Minute
	// wakerListenWait bounds the wait for a server's waker to take a new port;
	// it asks for its routes every second.
	wakerListenWait = 15 * time.Second
	wakerListenPoll = 250 * time.Millisecond
	// engineWakeWait is how long the engine's ask for a wake waits before it is told to come back; the wake carries on.
	engineWakeWait = 10 * time.Second
	// wakerTokenKeep is how long an accepted waker token is not reviewed again.
	wakerTokenKeep = 30 * time.Second
	// wakerServiceAccount is the chart's account for the waker DaemonSet.
	wakerServiceAccount = "excalibase-waker"
	// How the chart lets clients reach the waker (SERVERLESS_WAKER_INGRESS). Only
	// Cilium: a source-range list cannot tell clients from pods behind kube-proxy's
	// masquerading.
	wakerIngressCilium = "cilium"
)

// wakerKube is what the sleep and the wake need of the Kubernetes client.
type wakerKube interface {
	warmpool.PublicRouter
	warmpool.PublicServiceReader
	Clientset() kubernetes.Interface
}

// serverlessWaker is the idle sleep and the waker's control-plane side (EXC-995).
type serverlessWaker struct {
	loop    *warmpool.SleepLoop
	handler *handler.WakerHandler
	wake    *warmpool.WakeService
	// projectWake is the wake the engine asks for, by project, when it cannot connect.
	projectWake *handler.ProjectWakeHandler
}

// serverlessIfReachable builds the idle sleep and the waker's handler only when
// the chart named a way for clients to reach the waker; otherwise it logs why and
// returns nil, so no database is routed to a waker nobody can reach.
func serverlessIfReachable(cfg config.AppConfig, ingress string, store warmPoolStore, kube k8s.KubeClient, parts *warmPoolParts, leader warmpool.Leader, keep warmpool.KeepReason) (*serverlessWaker, error) {
	if ingress == wakerIngressCilium {
		return buildServerless(cfg, store, kube, parts, leader, keep)
	}
	log.Printf("serverless warm pool: no database is put to sleep, SERVERLESS_WAKER_INGRESS is %q: the chart names no way for clients to reach the waker (the cluster serves cilium.io/v2/CiliumNetworkPolicy)", ingress)
	return nil, nil
}

func buildServerless(cfg config.AppConfig, store warmPoolStore, kube k8s.KubeClient, parts *warmPoolParts, leader warmpool.Leader, keep warmpool.KeepReason) (*serverlessWaker, error) {
	routing, routes := kube.(wakerKube)
	if !routes || cfg.PodNamespace == "" {
		return nil, errors.New("serverless waker: needs a Kubernetes client that routes Services and the platform namespace")
	}
	listed, err := warmpool.NewKubeServerless(serverlessProjects(store.FindAll), kube, routing)
	if err != nil {
		return nil, err
	}
	source, err := warmpool.NewKeptSource(listed, keep, warmpool.ReplicationReaderRule(kube))
	if err != nil {
		return nil, err
	}
	loop, err := warmpool.NewSleepLoop(warmpool.SleepLoopConfig{
		Source: source, Activity: warmpool.NewKubeActivity(kube), Tracker: warmpool.NewIdleTracker(), Pool: parts.pool,
		Routes: store, Public: routing, Clusters: kube, Disks: parts.inspector, Leader: leader,
		IdleAfter:  time.Duration(cfg.ServerlessIdleMinutes) * time.Minute,
		ListenWait: wakerListenWait, ListenPoll: wakerListenPoll,
	})
	if err != nil {
		return nil, err
	}
	wake, err := warmpool.NewWakeService(store, kube, warmpool.NewKubePods(routing.Clientset()), routing, parts.pool)
	if err != nil {
		return nil, err
	}
	tokens := k8s.NewWakerTokens(routing.Clientset(), cfg.PodNamespace, wakerServiceAccount, wakerapi.Audience, wakerTokenKeep)
	wakerHandler, err := handler.NewWakerHandler(tokens, store, wake)
	if err != nil {
		return nil, err
	}
	projectWake, err := handler.NewProjectWakeHandler(wake, engineWakeWait)
	if err != nil {
		return nil, err
	}
	return &serverlessWaker{loop: loop, handler: wakerHandler, wake: wake, projectWake: projectWake}, nil
}

// serverlessProjects names the databases of ACTIVE Kubernetes Postgres projects,
// whether one is serverless is its Cluster's to say, and holds every project in
// a status that will pass: any other status than ACTIVE loses its route.
func serverlessProjects(findAll func() ([]*domain.DatabaseInstance, error)) func(context.Context) (warmpool.ServerlessProjects, error) {
	return func(context.Context) (warmpool.ServerlessProjects, error) {
		instances, err := findAll()
		if err != nil {
			return warmpool.ServerlessProjects{}, fmt.Errorf("list projects: %w", err)
		}
		var projects warmpool.ServerlessProjects
		for _, inst := range instances {
			if inst != nil && heldStatus(inst.Status) {
				projects.Held = append(projects.Held, inst.ProjectID)
				continue
			}
			if !serverlessCandidate(inst) {
				continue
			}
			projects.Active = append(projects.Active, warmpool.ServerlessProject{
				ProjectID: inst.ProjectID, Namespace: inst.Namespace,
				Cluster: inst.Infra.PostgresCluster(), PublicService: inst.Infra.PostgresPublicService(),
			})
		}
		return projects, nil
	}
}

// heldStatus is a status a project passes through and leaves by itself: its route
// is kept. A settled status (failed, deleting, waiting out a deletion, backups
// pending delete) is not held: its route is dropped and its port given back.
func heldStatus(status string) bool {
	switch status {
	case domain.StatusProvisioning, string(domain.StatusPausing), string(domain.StatusResuming),
		string(domain.StatusRestoring), string(domain.StatusUpgrading):
		return true
	}
	return false
}

func serverlessCandidate(inst *domain.DatabaseInstance) bool {
	return inst != nil && inst.Status == string(domain.StatusActive) && inst.DBType == domain.PostgreSQL && !inst.NoDatabase &&
		inst.Namespace != "" && inst.DeploymentMode != domain.ModeDocker && inst.Infra.Validate() == nil
}
