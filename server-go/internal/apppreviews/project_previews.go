package apppreviews

import "context"

// PreviewIDs answers the id of every preview of the project that is on record, removals still to finish included: each
// may hold a database login that its own removal drops.
func (s *PostgresStore) PreviewIDs(ctx context.Context, projectID string) ([]string, error) {
	previews, err := s.ListProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(previews))
	for _, preview := range previews {
		ids = append(ids, preview.ID)
	}
	return ids, nil
}
