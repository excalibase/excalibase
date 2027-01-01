package main

import (
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// withReplicaCheck gives the metrics loop the check that tells staff of a read replica that receives nothing
// (EXC-1604). A single host has no replicas to look at.
func withReplicaCheck(metrics *service.MetricsService, cfg config.AppConfig, sqlStore storage.PlatformStore, kube k8s.KubeClient,
	provisioning *service.ProvisioningService, alerts *service.AlertingService, mail email.Sender) *service.MetricsService {
	if kube == nil || provisioning == nil || alerts == nil || cfg.ProvisionerMode == singleHostMode {
		return metrics
	}
	monitor := service.NewReplicaReceivingMonitor(provisioning, alerts, time.Now)
	if notifier := adminAlertNotifier(cfg, sqlStore, mail, alerts); notifier != nil {
		monitor.SetNotifier(notifier)
	}
	metrics.SetReplicaCheck(monitor)
	return metrics
}
