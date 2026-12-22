package main

import (
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// walArchiveSampler is the check that alerts when a database cluster has failed
// to archive WAL for too long (EXC-784), or nil when the platform has no CloudNativePG clusters to read.
func walArchiveSampler(cfg config.AppConfig, kube any, instances storage.InstanceStore, alerts *service.AlertingService, notifier service.AlertNotifier) service.LoopSampler {
	clusters, ok := kube.(service.ClusterLister)
	if !ok || instances == nil || cfg.ProvisionerMode == singleHostMode {
		return nil
	}
	monitor := service.NewWALArchiveMonitor(clusters, service.ProjectNamespaces(instances), alerts, cfg.WALArchiveAlertAfter, time.Now)
	monitor.SetPausedNamespaces(service.PausedNamespaces(instances))
	if notifier != nil {
		monitor.SetNotifier(notifier)
	}
	return monitor
}

// walBacklogSampler is the check that alerts when more WAL files wait for upload
// than the database's disk can spare (EXC-1046), whatever CloudNativePG says
// about archiving. Nil when the platform has no clusters to read or no way into
// their pods.
func walBacklogSampler(cfg config.AppConfig, kube any, instances storage.InstanceStore, alerts *service.AlertingService, notifier service.AlertNotifier) service.LoopSampler {
	clusters, ok := kube.(service.ClusterLister)
	exec, canExec := kube.(service.ExporterExec)
	if !ok || !canExec || instances == nil || alerts == nil || cfg.ProvisionerMode == singleHostMode {
		return nil
	}
	monitor := service.NewWALBacklogMonitor(clusters, service.ProjectNamespaces(instances), exec, alerts, time.Now)
	if notifier != nil {
		monitor.SetNotifier(notifier)
	}
	return monitor
}

// backupExpirySampler is the check that alerts when a project's backup login is still unrenewed
// long after the renewer should have replaced it (EXC-1061), whether or not the renewer runs. Nil
// when the platform mints no temporary logins or has no Kubernetes projects.
func backupExpirySampler(cfg config.AppConfig, kube any, instances storage.InstanceStore, alerts *service.AlertingService, notifier service.AlertNotifier) service.LoopSampler {
	client, ok := kube.(k8s.KubeClient)
	if !ok || client == nil || instances == nil || alerts == nil || cfg.BackupCredentialsProvider == "" || cfg.ProvisionerMode == singleHostMode {
		return nil
	}
	monitor := service.NewBackupCredentialExpiryMonitor(instances, client, alerts, cfg.BackupRenewWithin(), time.Now)
	if notifier != nil {
		monitor.SetNotifier(notifier)
	}
	return monitor
}

// tellCustomers lets an upload check tell the failing project's own owners as well as the platform's
// admins (EXC-1060). A nil sampler or notices has nothing to attach.
func tellCustomers(sampler service.LoopSampler, notices *service.CustomerDiskNotices, instances storage.InstanceStore) {
	linker, ok := sampler.(interface {
		SetCustomerNotices(service.CustomerUploads, service.ProjectsByNamespace)
	})
	if ok && notices != nil {
		linker.SetCustomerNotices(notices, service.ProjectsOfNamespaces(instances))
	}
}

// customerDiskNotices tells a project's owners when its disk fills and its uploads fail. The Studio
// warning needs only the alerts; the mail needs the mailer and the platform database's member list.
func customerDiskNotices(cfg config.AppConfig, sqlStore storage.PlatformStore, alerts *service.AlertingService, mail email.Sender) *service.CustomerDiskNotices {
	if alerts == nil {
		return nil
	}
	var audience service.OverBudgetAudience
	var sentLog service.DiskMailLog
	if pg, ok := sqlStore.(*pgstore.Store); ok {
		audience = creditAudience{store: pgstore.NewCreditNoticeStore(pg)}
		sentLog = pgstore.NewCustomerDiskMailLog(pg)
	}
	if !email.Configured(mail) || audience == nil {
		log.Printf("WARN: customer disk notices: no mailer or member list, so owners see the warning in Studio but are NOT mailed")
		return service.NewCustomerDiskNotices(alerts, sqlStore, nil, nil, nil, service.DiskNoticeConfig{})
	}
	return service.NewCustomerDiskNotices(alerts, sqlStore, audience, mail, sentLog, service.DiskNoticeConfig{
		From: cfg.EmailFromAddress, FromName: cfg.EmailFromName, SupportEmail: cfg.SupportEmail, StudioURL: cfg.StudioURL})
}

// wireRenewalAlerts makes the credential renewer raise an alert for a project
// whose renewal keeps failing (EXC-784), and reports whether it did.
func wireRenewalAlerts(cfg config.AppConfig, renewer *service.BackupCredentialRenewer, alerts *service.AlertingService, notifier service.AlertNotifier) bool {
	if alerts == nil {
		return false
	}
	renewer.SetAlerts(alerts, notifier, cfg.WALArchiveAlertAfter)
	return true
}

// wireRoleCertAlerts makes the role certificate renewer raise an alert for a
// project whose renewal or watcher restart keeps failing (EXC-887).
func wireRoleCertAlerts(cfg config.AppConfig, renewer *service.RoleCertificateRenewer, alerts *service.AlertingService, notifier service.AlertNotifier) bool {
	if alerts == nil {
		return false
	}
	renewer.SetAlerts(alerts, notifier, cfg.RoleCertAlertAfter)
	return true
}

// alertMailBatch gathers the alerts one root cause raises in the same pass into one mail.
const alertMailBatch = 30 * time.Second

// adminAlertNotifier mails the platform admins when an alert is raised, or is
// nil when there is no mailer or user table to find them in.
func adminAlertNotifier(cfg config.AppConfig, sqlStore storage.PlatformStore, mail email.Sender, alerts *service.AlertingService) service.AlertNotifier {
	users, ok := sqlStore.(storage.UserStore)
	if !ok || !email.Configured(mail) {
		return nil
	}
	config := service.AdminAlertMailConfig{
		Admins: service.PlatformAdminEmails{Users: users}, Sender: mail,
		From: cfg.EmailFromAddress, FromName: cfg.EmailFromName, DashboardURL: cfg.StudioURL, Batch: alertMailBatch}
	if alerts != nil {
		config.OpenAlerts = alerts.OpenPlatformMetrics
	}
	return service.NewAdminAlertMail(config)
}

// hostWALAlertsOf is the single-host sweep's alert wiring.
func hostWALAlertsOf(cfg config.AppConfig, sqlStore storage.PlatformStore, alerts *service.AlertingService, mail email.Sender) hostWALAlerts {
	return hostWALAlerts{
		on:       alerts != nil,
		alerts:   alerts,
		notifier: adminAlertNotifier(cfg, sqlStore, mail, alerts),
		after:    cfg.WALArchiveAlertAfter,
	}
}
