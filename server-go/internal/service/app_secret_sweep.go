package service

import (
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// SecretSweeper deletes the vault entries of an app's removed secret variables
// that no deploy the platform may still render names (EXC-1105).
type SecretSweeper interface {
	SweepApp(projectID, appID string)
}

// SetSecretSweeper sets who reaps an app's removed secret variables once a deploy
// of it succeeds: the deploy before it stops being the restore target then. Nil
// reaps none.
func (s *AppDeployService) SetSecretSweeper(sweeper SecretSweeper) { s.secretReaper = sweeper }

// sweepSecrets runs after a deploy succeeded. It never fails the deploy: a leftover entry is
// swept again by the next one.
func (s *AppDeployService) sweepSecrets(deploy *apphost.Deploy) {
	if s.secretReaper != nil {
		s.secretReaper.SweepApp(deploy.ProjectID, deploy.AppID)
	}
}

// ReapSecretsFrom makes a succeeded deploy delete, from vault, the entries of the app's removed secret
// variables that no kept deploy names (see apphost.SecretReaper).
func (s *AppDeployService) ReapSecretsFrom(vault apphost.SecretDeleter) {
	s.secretReaper = apphost.NewSecretReaper(vault, s.deploys, s.apps)
}

// recordFinish writes a deploy's outcome, then lets a success release the secrets it no longer needs.
func (s *AppDeployService) recordFinish(deploy *apphost.Deploy, now time.Time, appStatus string) {
	if err := s.deploys.Finish(deploy.ID, deploy.Status, deploy.FailureReason, now, appStatus); err != nil {
		log.Printf("finish deploy %s as %s: %v", deploy.ID, deploy.Status, err)
		return
	}
	if deploy.Status == apphost.DeployStatusSucceeded {
		s.sweepSecrets(deploy)
	}
}
