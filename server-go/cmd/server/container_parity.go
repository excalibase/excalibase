package main

import (
	"context"
	"log"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// containerParityLockID leads the parity check of project containers.
const containerParityLockID int64 = 0x6168_0acb_c0a1_7e01

// startContainerParity checks every few minutes, on the leading replica, that
// the previous release's writes and the projects table agree, and alerts when
// they do not (EXC-764 R1). It returns the stop, or nil when the store cannot
// read parity.
func startContainerParity(sqlStore storage.PlatformStore, alerts *service.AlertingService, notifier service.AlertNotifier) func() {
	checker, ok := sqlStore.(service.ContainerParityChecker)
	if !ok || alerts == nil {
		return nil
	}
	job := service.NewContainerParityJob(checker, alerts, service.NewLeadership(leaderLock(sqlStore, containerParityLockID)))
	if sweeper, ok := sqlStore.(service.ContainerSweeper); ok {
		job.SetSweeper(sweeper)
	}
	if notifier != nil {
		job.SetNotifier(notifier)
	}
	log.Printf("container parity check started (every %s)", service.ContainerParityEvery)
	return job.Start(context.Background(), service.ContainerParityEvery)
}
