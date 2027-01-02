package service

import (
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// settingsNote says what the next deploy runs when that is not the version again put back: a redeploy never edits the
// app (EXC-1624). It is worked out from the records each time and never stored.
func (s *AppDeployService) settingsNote(app *apphost.App, again *apphost.Deploy) string {
	if app.Image == again.Image || again.Digest != "" && strings.HasSuffix(app.Image, "@"+again.Digest) {
		return ""
	}
	if s.internal.Names(app.Image) {
		return "The app's settings are unchanged, so the next deploy runs the newest build again. To stay on this version, do not deploy before a corrected commit is built."
	}
	next := "so the next deploy runs that image again"
	if app.Image == again.ImageRef {
		if !s.nameHeldAnother(again) {
			return ""
		}
		next = "so the next deploy runs what that name holds then, not this version"
	}
	note := fmt.Sprintf("The app's settings are unchanged and still name %s, %s. To stay on this version, set the image to %s before the next deploy.",
		app.Image, next, again.Image)
	if app.WatchesImage() {
		note += " Auto-deploy is on and still runs the next image that is pushed under the name in the settings. With a digest in the settings, auto-deploy has nothing to follow."
	}
	return note
}

// nameHeldAnother is whether the last deploy by the name again was made from, other than a redeploy, ran another image.
// It reads its own rows: a caller's short page cannot tell.
func (s *AppDeployService) nameHeldAnother(again *apphost.Deploy) bool {
	deploys, err := s.deploys.ListByApp(again.ProjectID, again.AppID, recentDeploysScanned)
	if err != nil {
		log.Printf("deploys of app %s/%s, for what its settings run next: %v", again.ProjectID, again.AppID, err)
		return false
	}
	for _, deploy := range deploys {
		if deploy.RedeployOf == "" && deploy.Revision < again.Revision && deploy.ImageRef == again.ImageRef {
			return deploy.Digest != again.Digest
		}
	}
	return false
}

// withSettingsNote is deploys, the newest first, with the note on the one that serves when that one was put back.
func (s *AppDeployService) withSettingsNote(app *apphost.App, deploys []*apphost.Deploy) []*apphost.Deploy {
	for i, deploy := range deploys {
		if deploy.Kind == apphost.DeployKindResize {
			continue
		}
		if putBack(deploy) {
			noted := *deploy
			noted.SettingsNote = s.settingsNote(app, deploy)
			deploys[i] = &noted
		}
		break
	}
	return deploys
}

func putBack(deploy *apphost.Deploy) bool {
	return deploy.RedeployOf != "" && deploy.Status == apphost.DeployStatusSucceeded
}

// oneWithSettingsNote is withSettingsNote for a deploy read by itself.
func (s *AppDeployService) oneWithSettingsNote(app *apphost.App, deploy *apphost.Deploy) (*apphost.Deploy, error) {
	if !putBack(deploy) {
		return deploy, nil
	}
	deploys, err := s.deploys.ListByApp(app.ProjectID, app.ID, recentDeploysScanned)
	if err != nil {
		return nil, fmt.Errorf(errLookUpDeploy, err)
	}
	for _, listed := range s.withSettingsNote(app, deploys) {
		if listed.ID == deploy.ID {
			return listed, nil
		}
	}
	return deploy, nil
}
