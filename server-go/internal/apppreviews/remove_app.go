package apppreviews

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// removeApp deletes the preview's hidden app, workload and route; one already gone is what this wanted. An app that
// holds the preview's name but is not this app's preview is not ours to delete: the row goes alone.
func (s *Service) removeApp(ctx context.Context, preview *Preview) error {
	sibling, err := s.apps.Get(preview.ProjectID, preview.PreviewAppID())
	if err != nil || sibling == nil {
		return err
	}
	if sibling.PreviewOf != preview.AppID {
		log.Printf("app previews: the app %s is not a preview of %s; left alone, preview %s dropped", sibling.ID, preview.AppID, preview.ID)
		return nil
	}
	if err := s.teardown.DeleteApp(ctx, preview.ProjectID, sibling.ID, true); err != nil && !errors.Is(err, apphost.ErrAppNotFound) {
		return fmt.Errorf("remove the preview's app: %w", err)
	}
	return nil
}
