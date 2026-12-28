package service

import (
	"log"
	"strings"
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
func (s *AppDeployService) ReapSecretsFrom(vault apphost.SecretVault, marks apphost.ReapMarks) {
	if vault == nil || marks == nil {
		return
	}
	s.secretReaper = apphost.NewSecretReaper(vault, marks, s.deploys, s.apps)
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

// sweepProjectSecrets runs after a standby ended in a project: the deploy it kept warm stops being a
// switch-back target, so the secrets only it named can go. stopped is how many standbys ended.
func (s *AppDeployService) sweepProjectSecrets(projectID string, stopped int) {
	if s.secretReaper == nil || stopped == 0 {
		return
	}
	apps, err := s.apps.List(projectID)
	if err != nil {
		log.Printf("standby sweep: list the apps of project %s for the secret sweep: %v", projectID, err)
		return
	}
	for _, app := range apps {
		s.secretReaper.SweepApp(app.ProjectID, app.ID)
	}
}

// SecretGoneError refuses a redeploy of an older deploy that used secret variables whose values were deleted
// when they were removed from the app.
type SecretGoneError struct{ Names []string }

func (e *SecretGoneError) Error() string {
	return "that deploy used " + strings.Join(e.Names, ", ") + ", which was removed from the app and whose value is no longer kept; set " +
		"it again on the app and deploy, or redeploy a newer deploy"
}

// CustomerSentence is what the customer reads of this refusal: it names only their own variables. Without it
// the sentence of ErrRollbackImageRemoved, which this refusal matches, would be read instead.
func (e *SecretGoneError) CustomerSentence() string { return e.Error() }

// Is makes the refusal the same answer for the customer as a redeploy whose image was removed (a 422 with this
// text): both mean an older deploy cannot run again as it was.
func (e *SecretGoneError) Is(target error) bool { return target == ErrRollbackImageRemoved }

// refuseGoneSecrets refuses a redeploy that cannot render: a secret variable of the source deploy has no value
// any more. It runs before a deploy is recorded, so nothing is created and the cluster is not touched.
func (s *AppDeployService) refuseGoneSecrets(source *apphost.Deploy) error {
	if s.resolver == nil {
		return nil
	}
	var gone []string
	for _, v := range source.Config.Env {
		if v.Kind != apphost.KindSecret || v.Secret == nil {
			continue
		}
		if _, err := s.resolver.ResolveSecret(source.ProjectID, *v.Secret); err != nil {
			gone = append(gone, v.Name)
		}
	}
	if len(gone) == 0 {
		return nil
	}
	return &SecretGoneError{Names: gone}
}
