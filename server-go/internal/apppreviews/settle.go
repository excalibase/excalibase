package apppreviews

import (
	"context"
	"errors"
)

// ErrNotBuilding: the preview was settled, or moved on to another commit, by someone else first.
var ErrNotBuilding = errors.New("the preview is no longer building this commit")

// FailBuilding records a failed deploy of the commit the preview is still building; ErrNotBuilding when it no longer is.
func (s *Service) FailBuilding(ctx context.Context, projectID, id, sha, buildID, reason string) error {
	return s.store.FailBuilding(ctx, projectID, id, sha, buildID, reason)
}

// Ready records that the preview now serves deployedSHA and answers it, for its link.
func (s *Service) Ready(ctx context.Context, projectID, appID, id, deployedSHA, buildID string) (*Preview, error) {
	if err := s.store.MarkReady(ctx, projectID, id, deployedSHA, buildID); err != nil {
		return nil, err
	}
	preview, err := s.store.Get(ctx, projectID, appID, id)
	if err != nil {
		return nil, err
	}
	if preview == nil {
		return nil, ErrNotFound
	}
	return preview, nil
}

// Fail records why a preview could not be built or run.
func (s *Service) Fail(ctx context.Context, projectID, id, reason string) error {
	return s.store.Fail(ctx, projectID, id, reason)
}
