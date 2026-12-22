package main

import (
	"context"
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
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
// project, so a deletion reaches every gateway call within that time.
type s3KeyServing struct{ guard *orgguard.Guard }

func (s s3KeyServing) CheckServing(ctx context.Context, projectID string) error {
	running, err := s.guard.CheckRunning(ctx, projectID)
	switch {
	case errors.Is(err, orgguard.ErrOrgSuspended):
		return s3keys.ErrOwnerSuspended
	case err != nil:
		return err
	case !running:
		return s3keys.ErrProjectNotServing
	}
	return nil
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
	return buildS3Keys(sqlStore, s3keys.NewVaultSecrets(vc), s3KeyStanding{members: members}, s3KeyBuckets{storage: storageSvc})
}

// buildS3Keys is newS3Keys with its collaborators given, so a test can run the
// real wiring against the platform database. Every gateway call asks the
// project's standing through the org guard (EXC-1106). The guard is told no
// replica count: the pods' heartbeats set it for every guard (SetLiveReplicas),
// and this keeps main.go, which is over the complexity limit, untouched.
func buildS3Keys(sqlStore storage.PlatformStore, secrets s3keys.Secrets, standing s3keys.CanUser, buckets s3keys.BucketExister) *s3keys.Service {
	keys := s3keys.NewService(s3keys.NewPostgresStore(sqlStore.DB()), secrets, standing, buckets)
	keys.SetServing(s3KeyServing{guard: newOrgGuard(0, sqlStore, sqlStore)})
	return keys
}

// wireS3Keys revokes a deleted project's keys and serves them to Studio and MCP.
func wireS3Keys(cfg config.AppConfig, keys *s3keys.Service, sqlStore storage.PlatformStore, provSvc *service.ProvisioningService) *handler.S3KeysHandler {
	if keys == nil {
		return nil
	}
	provSvc.SetS3KeyPurger(keys)
	h := handler.NewS3KeysHandler(keys, cfg.S3PublicURL)
	h.SetAuditLog(sqlStore)
	if cfg.S3PublicURL == "" {
		log.Println("WARN: S3_PUBLIC_URL is not set; Studio cannot tell S3 clients where the gateway is")
	}
	return h
}
