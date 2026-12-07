package apppreviews

import "context"

func (f *fakeStore) FailBuilding(ctx context.Context, project, id, _, _, reason string) error {
	return f.Fail(ctx, project, id, reason)
}
