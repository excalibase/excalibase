package main

import (
	"context"
	"time"

	"github.com/docker/docker/client"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/dockerapps"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

// heldBackupStore records held backups and finds the container of a database.
type heldBackupStore interface {
	storage.HeldServiceBackupWriter
	ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
}

// heldBackupWriterOf is the writer of held backups (EXC-944), or nil for a store that cannot record them.
// It writes only.
func heldBackupWriterOf(sqlStore storage.PlatformStore, backups service.BackupStorageSource, flags features.Flags) *service.HeldBackupWriter {
	records, ok := sqlStore.(heldBackupStore)
	if !ok {
		return nil
	}
	return service.NewHeldBackupWriter(records, records, backups, heldUploaderFactory(), flags)
}

// wireHeldBackupWriter adds the held backup step to removals, reaching a database in its pod on a cluster
// and in its container on a single host.
func wireHeldBackupWriter(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService, k8sClient k8s.KubeClient, dockerClient provisioner.DockerClient, flags features.Flags) {
	writer := heldBackupWriterOf(sqlStore, provSvc, flags)
	if writer == nil {
		return
	}
	if k8sClient != nil {
		writer.SetDumpStreamer(domain.ModeK8s, service.NewPodDumpStreamer(k8sClient))
		writer.SetNamespaceProber(k8sClient)
	}
	if raw, ok := dockerClient.(interface{ RawClient() *client.Client }); ok && raw.RawClient() != nil {
		writer.SetDumpStreamer(domain.ModeDocker, service.NewContainerDumpStreamer(service.NewDockerStreamer(raw.RawClient())))
	}
	provSvc.SetHeldBackupWriter(writer)
}

// wireDeletionPause gives a scheduled deletion the pause that stops the project's database, and the held backup of
// the removal that follows the same pause to start it again for its dump (EXC-944).
func wireDeletionPause(provSvc *service.ProvisioningService, pauseSvc *service.PauseService) {
	provSvc.SetDeletionPauser(pauseSvc)
	provSvc.SetHeldBackupStarter(pauseSvc)
}

// appDiskReadTimeout bounds one app disk's read, the length of a held backup.
const appDiskReadTimeout = 2 * time.Hour

// heldAppDiskSources are what reads an app's disk: the Kubernetes client where it can, and a single host's runtime.
type heldAppDiskSources struct {
	kube    k8s.KubeClient
	runtime *dockerapps.Runtime
	opts    k8s.DiskJobOptions
}

// wireHeldAppDisks adds the held backup of app disks to removals (EXC-944): on a cluster each disk is tarred in a short
// pod, on a single host through the engine's archive call. It says whether a writer was wired: a store that cannot record
// held backups gets none, and nothing is then half done.
func wireHeldAppDisks(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService, apps apphost.Store, sources heldAppDiskSources, flags features.Flags) bool {
	records, ok := sqlStore.(heldBackupStore)
	if !ok || apps == nil {
		return false
	}
	writer := service.NewHeldAppDiskWriter(records, records, apps, provSvc, heldUploaderFactory(), flags)
	if pods, ok := sources.kube.(service.AppDiskPods); ok {
		writer.SetStreamer(domain.ModeK8s, service.NewPodAppDiskStreamer(pods, sources.opts))
	}
	if sources.kube != nil {
		writer.SetNamespaceProber(sources.kube)
	}
	if sources.runtime != nil {
		writer.SetStreamer(domain.ModeDocker, sources.runtime)
	}
	provSvc.SetHeldAppDiskWriter(writer)
	return true
}

// heldUploaderFactory opens the platform backup store for a held backup.
func heldUploaderFactory() service.ObjectUploaderFactory {
	pathStyle := backupUsePathStyle()
	return func(ctx context.Context, creds *domain.S3Credentials) (service.ObjectUploader, error) {
		return service.NewAWSS3Uploader(ctx, service.AWSS3UploaderConfig{AccessKeyID: creds.AccessKeyID, SecretAccessKey: creds.SecretAccessKey,
			Region: creds.Region, Endpoint: creds.Endpoint, UsePathStyle: pathStyle})
	}
}

// wireHeldBackupWaker lets a held backup wake a serverless database the warm pool put to sleep, through the pool's own
// wake, which marks its route awake. Without a held backup writer there is nothing to give it to.
func wireHeldBackupWaker(provSvc *service.ProvisioningService, clusters warmpool.ClusterReader, wake warmpool.ClusterWaker) error {
	waker, err := warmpool.NewBackupWaker(clusters, wake, service.HeldBackupWakeTimeout)
	if err != nil {
		return err
	}
	provSvc.SetHeldBackupWaker(waker)
	return nil
}

// filesPurgerOf is the storage service as the purge of held files, or a nil interface when file storage is off.
func filesPurgerOf(storageSvc *storagesvc.Service) service.ProjectObjectPurger {
	if storageSvc == nil {
		return nil
	}
	return storageSvc
}

// heldFilesStore records held files and finds the container of a database.
type heldFilesStore interface {
	storage.HeldFilesWriter
	storage.RetainedServiceBackupStore
	ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error)
}

// wireTeardownFiles gives a removal its files step: the purge, and where backups are held the keep-the-files decision.
func wireTeardownFiles(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService, flags features.Flags, storageSvc *storagesvc.Service) {
	provSvc.SetObjectPurger(storageSvc)
	wireHeldFiles(sqlStore, provSvc, flags, storageSvc)
}

// wireHeldFiles keeps a removed database's stored files while its backups are held (EXC-944), only where the retained
// purge that later clears them runs: a store that holds retained backups, and file storage on.
func wireHeldFiles(sqlStore storage.PlatformStore, provSvc *service.ProvisioningService, flags features.Flags, storageSvc *storagesvc.Service) {
	store, ok := sqlStore.(heldFilesStore)
	if !ok || storageSvc == nil {
		return
	}
	provSvc.SetHeldFiles(service.NewHeldProjectFiles(store, store, flags, storageSvc))
}
