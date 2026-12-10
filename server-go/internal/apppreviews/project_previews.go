package apppreviews

import "context"

// PreviewIDs answers the id of every preview of the project that is on record and not being removed. A removal's login
// is closed and dropped, so a restore that brings it back must not keep it.
func (s *PostgresStore) PreviewIDs(ctx context.Context, projectID string) ([]string, error) {
	previews, err := s.ListProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(previews))
	for _, preview := range previews {
		if preview.Status != StatusRemoving {
			ids = append(ids, preview.ID)
		}
	}
	return ids, nil
}
