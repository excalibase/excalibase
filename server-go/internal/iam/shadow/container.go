package shadow

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

func (s *Shadow) withBoundContainer(ctx context.Context, caller decision.Caller, row routepolicy.Row, resource decision.Resource) decision.Caller {
	return decision.BindContainer(ctx, s.directory, caller, row, resource)
}
