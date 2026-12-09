package sitebuilds

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
)

// ErrPreviewDatabaseLoginsRemain: the setting is off, but a preview's database login could not be taken back yet.
var ErrPreviewDatabaseLoginsRemain = errors.New("the setting is off, but some previews' database logins could not be taken back yet; turn it off again to retry")

var errNoPreviewDatabase = &InputError{Reason: "this install cannot give a preview access to the database"}

var errDatabaseURLNamed = &InputError{Reason: "the preview variables name DATABASE_URL, which the database login takes: remove that variable first"}

// SetAppPreviewDatabase lets the app's previews read the project's database through a read-only login of their own,
// or takes that away. Turning it on is refused where the project's database cannot give such a login; turning it off
// takes the login from every preview now. The setting is saved first, so no later deploy gets a login it should not.
func (s *Service) SetAppPreviewDatabase(ctx context.Context, projectID, appID string, read bool) (PreviewSettings, error) {
	connection, err := s.previewApp(ctx, projectID, appID)
	if err != nil {
		return PreviewSettings{}, err
	}
	control := s.apps.PreviewDatabase
	if control == nil {
		return PreviewSettings{}, errNoPreviewDatabase
	}
	if read {
		if err := s.checkDatabaseRead(ctx, projectID, connection, control); err != nil {
			return PreviewSettings{}, err
		}
	}
	if err := s.store.SaveAppPreviewDatabase(ctx, projectID, appID, read); err != nil {
		return PreviewSettings{}, err
	}
	if !read {
		if err := control.WithdrawDatabaseAccess(ctx, projectID, appID); err != nil {
			return PreviewSettings{}, fmt.Errorf("%w: %w", ErrPreviewDatabaseLoginsRemain, err)
		}
	}
	return s.AppPreviewSettings(ctx, projectID, appID)
}

// checkDatabaseRead refuses what would leave a preview with no login or with the Admin's variable replaced.
func (s *Service) checkDatabaseRead(ctx context.Context, projectID string, connection *AppConnection, control PreviewDatabaseControl) error {
	for _, variable := range connection.Previews.Variables {
		if variable.Name == apphost.PreviewDatabaseEnvName {
			return errDatabaseURLNamed
		}
	}
	err := control.DatabaseSupported(ctx, projectID)
	if err == nil {
		return nil
	}
	var refusal *apppreviews.DatabaseRefusal
	if errors.As(err, &refusal) {
		return &InputError{Reason: refusal.Reason}
	}
	return err
}
