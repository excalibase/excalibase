package accountdelete

import "context"

// The hand over brings a project back with protection off (EXC-1324); the fake keeps no protection.

func (p *fakeProjects) ReturnProjectUnprotected(ctx context.Context, id string) error {
	p.unprotected = append(p.unprotected, id)
	return p.CancelProjectDeletion(ctx, id)
}
