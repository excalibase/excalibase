package service

import (
	"context"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// followRotation is a pull password rotated while the deploy ran: the
// platform's credential is never removed, only renewed, so every pull secret
// takes the new one rather than being deleted from under running apps.
func (s *AppDeployService) followRotation(ctx context.Context, projectID, namespace, registry string, cred *apphost.RegistryCredential) error {
	auth := k8s.RegistryAuth{Registry: registry, Username: cred.Username, Password: cred.Password}
	if stale, err := s.runtime.RefreshRegistryPullSecrets(ctx, namespace, projectID, auth); err != nil {
		log.Printf("project %s: refresh the pull secrets: %v", projectID, err)
		return said(fmt.Sprintf("the pull credential rotated while the app deployed; these apps still hold the old one: %v", stale))
	}
	return nil
}
