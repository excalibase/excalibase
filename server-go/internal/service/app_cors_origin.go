package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// CorsOrigins is the project's CORS list, where an owner key marks the origins the platform added.
type CorsOrigins interface {
	AddCorsOrigin(ctx context.Context, projectID, origin, owner string) (bool, []string, error)
	ReleaseAppCorsOrigins(ctx context.Context, projectID, owner string) ([]string, error)
	ListOwners(ctx context.Context, prefix string) ([]storage.CorsOwner, error)
}

// SetCorsOrigins makes an app's own addresses allowed origins of its project's API.
func (s *AppDeployService) SetCorsOrigins(origins CorsOrigins) { s.corsOrigins = origins }

// allowNewAddress lists the app's origin the first time a deploy serves that address: a new app, a new name or a
// new app domain. An address deployed before is left alone, so an origin its owner removed stays removed. A
// preview is skipped: its API access is an Admin's choice. It runs before the deploy is recorded, so a failed
// write is tried again by the next deploy.
func (s *AppDeployService) allowNewAddress(ctx context.Context, app *apphost.App, url string) error {
	if s.corsOrigins == nil || url == "" || app.PreviewOf != "" {
		return nil
	}
	served, err := s.deploys.HasDeployedURL(app.ProjectID, app.ID, url)
	if err != nil || served {
		return err
	}
	return s.addOrigin(ctx, app.ProjectID, url, app.ID)
}

// addOrigin lists one exact origin as owner's. A full list is the owner's to prune and does not stop the caller.
func (s *AppDeployService) addOrigin(ctx context.Context, projectID, origin, owner string) error {
	if s.corsOrigins == nil {
		return nil
	}
	_, _, err := s.corsOrigins.AddCorsOrigin(ctx, projectID, origin, owner)
	if errors.Is(err, domain.ErrInvalidCorsOrigin) {
		log.Printf("app origin not added to the CORS list of project %q: %q", projectID, err.Error())
		return nil
	}
	if err != nil {
		return fmt.Errorf("add the app's origin to the CORS allowlist: %w", err)
	}
	return nil
}

func (s *AppDeployService) releaseOrigins(ctx context.Context, projectID, owner string) error {
	if s.corsOrigins == nil {
		return nil
	}
	if _, err := s.corsOrigins.ReleaseAppCorsOrigins(ctx, projectID, owner); err != nil {
		return fmt.Errorf("remove the app's origin from the CORS allowlist: %w", err)
	}
	return nil
}

// releaseAllOrigins removes what the app's own address and its custom domains added.
func (s *AppDeployService) releaseAllOrigins(ctx context.Context, projectID, appID string) error {
	if s.corsOrigins == nil {
		return nil
	}
	owners, err := s.corsOrigins.ListOwners(ctx, appDomainOwner(appID, ""))
	if err != nil {
		return fmt.Errorf("list the app's domain origins: %w", err)
	}
	failures := []error{s.releaseOrigins(ctx, projectID, appID)}
	for _, held := range owners {
		if held.ProjectID == projectID {
			failures = append(failures, s.releaseOrigins(ctx, projectID, held.Owner))
		}
	}
	return errors.Join(failures...)
}

func appDomainOwner(appID, domainID string) string { return "appdomain-" + appID + "-" + domainID }
