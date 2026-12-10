package apppreviews

import (
	"context"
	"errors"
	"fmt"
)

// errLoginPending is a removal done but for the preview's database login, which a stopped database cannot drop: the
// row stays REMOVING for the sweep. It is not a failure of the removal, so a project whose database is stopped can
// still be deleted; the database and every login in it go with the project.
var errLoginPending = errors.New("the preview's database login is dropped when the database runs again")

// finishRemoval deletes the preview's app, then its row and builds. Each step is safe to repeat: an app that is
// gone and a row another remover deleted are what this wanted. The app is deleted only if it is this preview's.
func (s *Service) finishRemoval(ctx context.Context, preview *Preview) error {
	appErr := s.removeApp(ctx, preview)
	loginErr := s.revokeDatabase(ctx, preview) // after the app: a deploy cannot make the login again once the app is gone
	pending := errors.Is(loginErr, ErrDatabaseUnreachable)
	if pending {
		loginErr = nil // a stopped database holds no session; the login is dropped when it runs again
	}
	if appErr != nil {
		return errors.Join(appErr, loginErr)
	}
	if loginErr != nil {
		return loginErr
	}
	if err := s.releaseOrigin(ctx, preview); err != nil {
		return err
	}
	if pending {
		return errLoginPending // the row stays REMOVING and the sweep drops the login once the database runs
	}
	if err := s.store.Delete(ctx, preview.ProjectID, preview.ID); err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	return nil
}

// removeKeepingLogin is Remove for an app's delete: a login that a stopped database cannot drop is an error, not a
// wait, because the app's row (and the preview's with it) goes next and the database stays.
func (s *Service) removeKeepingLogin(ctx context.Context, projectID, appID, id string) error {
	preview, err := s.store.Get(ctx, projectID, appID, id)
	if err != nil {
		return err
	}
	if preview == nil {
		return ErrNotFound
	}
	if err := s.store.MarkRemoving(ctx, projectID, id); err != nil {
		return err
	}
	err = s.finishRemoval(ctx, preview)
	if errors.Is(err, errLoginPending) {
		return fmt.Errorf("%w: start the project's database, then delete the app again", err)
	}
	return err
}
