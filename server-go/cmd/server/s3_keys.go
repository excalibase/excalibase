package main

import (
	"context"
	"errors"
	"log"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// s3KeyStanding answers by the deploy route's own role checks (EXC-630 decision 2): an active account
// with project access on the Developer rung keeps the key. The policies judge its use by the storage action
// its permissions need, and a policy only refuses that use; it never revokes the key.
type s3KeyStanding struct{ members custommw.DeployTokenStanding }

func (s s3KeyStanding) CanUse(ctx context.Context, key *s3keys.Key) (s3keys.Standing, error) {
	var standing s3keys.Standing
	for _, action := range s3KeyActions(key) {
		member, err := s.members.StandingFor(ctx, key.CreatedBy, key.ProjectID, action)
		if err != nil || !member.CanDeploy {
			return s3keys.Standing{MayKeep: member.CanDeploy}, err
		}
		standing.MayKeep = true
		standing.PolicyRefused = standing.PolicyRefused || member.PolicyRefused
	}
	return standing, nil
}

// s3KeyActions are the storage actions a key's permissions need: reading when it can read, writing when it
// can write or delete. A key with no permission is judged by reading, as the least a key can do.
func s3KeyActions(key *s3keys.Key) []authz.Action {
	var actions []authz.Action
	if key.Read {
		actions = append(actions, authz.StorageReadObjects)
	}
	if key.Write || key.Delete {
		actions = append(actions, authz.StorageWriteObjects)
	}
	if len(actions) == 0 {
		actions = append(actions, authz.StorageReadObjects)
	}
	return actions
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
func newS3Keys(sqlStore storage.PlatformStore, instances storage.InstanceStore, vc vaultclient.VaultClient,
	storageSvc *storagesvc.Service, flags features.Flags) *s3keys.Service {
	if storageSvc == nil || vc == nil {
		return nil
	}
	standing := s3KeyStanding{members: custommw.DeployTokenStanding{Users: sqlStore, Instances: instances, Orgs: sqlStore, Policy: projectPolicyOf(sqlStore, flags)}}
	return s3keys.NewService(s3keys.NewPostgresStore(sqlStore.DB()), s3keys.NewVaultSecrets(vc), standing, s3KeyBuckets{storage: storageSvc})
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
