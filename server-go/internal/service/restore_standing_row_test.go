package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// rebuildsElsewhere records a new container on the project it replaced, as the
// single host does, and keeps which one each close and copy was asked of.
type rebuildsElsewhere struct {
	*inPlaceWorld
	closedAt, copiedAt []string
}

func (c *rebuildsElsewhere) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	if err := c.inPlaceWorld.ReplaceDatabase(ctx, inst, target); err != nil {
		return err
	}
	inst.Namespace = "rebuilt"
	return nil
}

func (c *rebuildsElsewhere) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	c.closedAt = append(c.closedAt, inst.Namespace)
	return c.inPlaceWorld.StopWrites(ctx, inst)
}

func (c *rebuildsElsewhere) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	c.copiedAt = append(c.copiedAt, inst.Namespace)
	return c.inPlaceWorld.TakeSafetyBackup(ctx, inst)
}

// What follows a replace addresses the database that stands now (EXC-1271).
func TestInPlaceRestore_TheRollbackClosesAndCopiesTheRebuiltContainer(t *testing.T) {
	w, restorer := newInPlaceWorld(t, inPlaceProject())
	w.probeErrs = []error{errors.New("the check failed")}
	cluster := &rebuildsElsewhere{inPlaceWorld: w}

	_ = restorer.Restore(context.Background(), cluster, "proj-a", restoreAt())

	if len(cluster.closedAt) != 2 || cluster.closedAt[1] != "rebuilt" || len(cluster.copiedAt) != 2 || cluster.copiedAt[1] != "rebuilt" {
		t.Errorf("closed at %q, copied at %q", cluster.closedAt, cluster.copiedAt)
	}
}
