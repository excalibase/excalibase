package main

import (
	"context"

	"github.com/docker/docker/client"
	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// newRetainedBackupsHandler lists an org's held service backups, and restores or downloads them where the platform
// can (EXC-944); nil when the store keeps none.
func newRetainedBackupsHandler(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService, k8sClient k8s.KubeClient, docker provisioner.DockerClient, linkOrigin string) *handler.RetainedBackupsHandler {
	source, ok := sqlStore.(storage.RetainedServiceBackupReader)
	if !ok {
		return nil
	}
	h := handler.NewRetainedBackupsHandler(source, sqlStore)
	if restorer := heldBackupRestorerOf(sqlStore, provSvc, k8sClient, docker, linkOrigin); restorer != nil {
		h.SetActions(restorer)
	}
	return h
}

// heldRestoreStore is the part of the platform store a held backup restore reads and audits through.
type heldRestoreStore interface {
	storage.RetainedServiceBackupReader
	storage.ContainerFinder
	FindByProjectID(projectID string) (*domain.DatabaseInstance, error)
	LogAudit(ctx context.Context, entry *domain.AuditEntry) error
}

// heldBackupRestorerOf builds the restorer, or nil where nothing could be restored: no store for it, no provisioning,
// or no way into a database. It sits behind the same project-containers gate as the list it acts on.
func heldBackupRestorerOf(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService, k8sClient k8s.KubeClient, docker provisioner.DockerClient, linkOrigin string) *service.HeldBackupRestorer {
	store, ok := sqlStore.(heldRestoreStore)
	if !ok || provSvc == nil {
		return nil
	}
	pathStyle := backupUsePathStyle()
	open := func(ctx context.Context, creds *domain.S3Credentials) (service.HeldObjectStore, error) {
		return service.NewAWSS3Uploader(ctx, service.AWSS3UploaderConfig{AccessKeyID: creds.AccessKeyID, SecretAccessKey: creds.SecretAccessKey,
			Region: creds.Region, Endpoint: creds.Endpoint, UsePathStyle: pathStyle})
	}
	restorer := service.NewHeldBackupRestorer(service.HeldBackupRestorerDeps{Backups: store, Containers: store, Databases: provSvc,
		Instances: store, Storage: provSvc, Open: open, Audit: store, LinkOrigin: linkOrigin})
	if k8sClient != nil {
		restorer.SetLoader(domain.ModeK8s, service.NewPodDumpStreamer(k8sClient))
	}
	if raw, ok := docker.(interface{ RawClient() *client.Client }); ok && raw.RawClient() != nil {
		restorer.SetLoader(domain.ModeDocker, service.NewContainerDumpStreamer(service.NewDockerStreamer(raw.RawClient())))
	}
	return restorer
}

// mountRetainedBackups adds the held-backups list, and its restore and download, to the org routes, while project
// containers are on: only a container delete holds backups.
func mountRetainedBackups(d *handlerDeps) {
	if d.retainedBackups != nil && d.orgHandler != nil {
		d.orgHandler.SetRetainedBackups(d.retainedBackups)
	}
}

// mountHeldBackupDownload serves the download links (EXC-1136) outside the session group: each carries its own token.
func mountHeldBackupDownload(r chi.Router, d *handlerDeps) {
	if d.retainedBackups != nil && d.orgHandler != nil {
		d.retainedBackups.LinkRoutes(r)
	}
}
