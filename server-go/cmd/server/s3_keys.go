package main

import (
	"context"
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// s3KeyStanding answers by the deploy route's own checks: an active account
// with project access on the Developer rung (EXC-630 decision 2).
type s3KeyStanding struct{ members custommw.DeployTokenStanding }

func (s s3KeyStanding) CanUse(ctx context.Context, userID, projectID string) (bool, error) {
	standing, err := s.members.Standing(ctx, userID, projectID)
	if err == nil && standing.Held {
		return false, s3keys.ErrStandingHeld
	}
	return standing.CanDeploy, err
}

// s3KeyServing tells the keys which projects may be served: the same read the
// function runtime uses (orgguard CheckRunning), cached a few seconds per
// project, so a deletion reaches every gateway call within that time. A
// project that exists but is not live (pausing, paused, failed)
// answers read-only: a deleted project passes through PAUSING
// before PENDING_DELETION, and its key must not write meanwhile (EXC-1106).
// A project container carries no status on the guard and serves as before.
type s3KeyServing struct{ guard *orgguard.Guard }

func (s s3KeyServing) CheckServing(ctx context.Context, projectID string) error {
	running, status, err := s.guard.CheckRunningStatus(ctx, projectID)
	switch {
	case errors.Is(err, orgguard.ErrOrgSuspended):
		return s3keys.ErrOwnerSuspended
	case err != nil:
		return err
	case !running:
		return s3keys.ErrProjectNotServing
	case status != "" && !takesWrites(status):
		return s3keys.ErrProjectReadOnly
	}
	return nil
}

// takesWrites is the statuses in which the customer's project is live and a key may change files: ACTIVE, and
// UPGRADING and RESUMING, where a plan change must not break uploads. Everything else that is not under teardown
// (pausing, paused, failed) is read-only.
func takesWrites(status string) bool {
	return domain.IsActive(status) || status == string(domain.StatusUpgrading) || status == string(domain.StatusResuming)
}

type s3KeyBuckets struct{ storage *storagesvc.Service }

func (b s3KeyBuckets) BucketExists(ctx context.Context, projectID, name string) (bool, error) {
	_, err := b.storage.Bucket(ctx, projectID, name)
	if errors.Is(err, storagesvc.ErrBucketNotFound) {
		return false, nil
	}
	return err == nil, err
}

// newS3Keys builds the S3 access key service (EXC-630). It needs the object
// store and the vault; without either there is nothing to issue keys for.
func newS3Keys(members custommw.DeployTokenStanding, sqlStore storage.PlatformStore, vc vaultclient.VaultClient,
	storageSvc *storagesvc.Service) *s3keys.Service {
	if storageSvc == nil || vc == nil {
		return nil
	}
	return s3keys.NewService(s3keys.NewPostgresStore(sqlStore.DB()), s3keys.NewVaultSecrets(vc), s3KeyStanding{members: members}, s3KeyBuckets{storage: storageSvc})
}

// serveS3KeysByProject makes every gateway call ask the project's standing
// through the org guard, told the configured replica count like every other
// guard (EXC-916, EXC-1106). Called from wireS3Keys, in the same expression
// that builds the gateway handler, so the gateway never runs without it.
func serveS3KeysByProject(cfg config.AppConfig, keys *s3keys.Service, sqlStore storage.PlatformStore) {
	keys.SetServing(s3KeyServing{guard: newOrgGuard(cfg.ProvisioningReplicas, sqlStore, sqlStore)})
}

// wireS3Keys revokes a deleted project's keys and serves them to Studio and MCP. Keys that exist are always revoked
// with their project and the gateway always asks the project's standing; the key routes (Studio and MCP) exist only
// where S3 is offered, so no key is issued with an empty endpoint (EXC-1075).
func wireS3Keys(cfg config.AppConfig, keys *s3keys.Service, sqlStore storage.PlatformStore, provSvc *service.ProvisioningService) *handler.S3KeysHandler {
	if keys == nil {
		return nil
	}
	provSvc.SetS3KeyPurger(keys)
	serveS3KeysByProject(cfg, keys, sqlStore)
	if !cfg.S3Offered() {
		log.Println("INFO: S3 access keys are not offered: the key routes are not mounted (set S3_PUBLIC_URL, which the chart does with s3Gateway.enabled)")
		return nil
	}
	h := handler.NewS3KeysHandler(keys, cfg.S3PublicURL)
	h.SetAuditLog(sqlStore)
	return h
}
