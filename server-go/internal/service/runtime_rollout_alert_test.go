package service

import (
	"context"
	"strings"
	"testing"
)

// EXC-1290: a stuck runtime rollout is one open alert that names the project, closed when it rolls out.
func TestAStuckRuntimeRolloutIsOneAlertNamingTheProject(t *testing.T) {
	alerts := NewAlertingService(t.TempDir())
	e := NewRetryEscalator(alerts, nil, 3)
	e.RuntimeRolloutStuck(context.Background(), "proj-a")
	e.RuntimeRolloutStuck(context.Background(), "proj-a")
	if open := alerts.GetActiveAlerts(); len(open) != 1 || !strings.Contains(open[0].Message, "proj-a") {
		t.Fatalf("open alerts %+v", open)
	}
	e.RuntimeRolledOut(context.Background(), "proj-a")
	if open := alerts.GetActiveAlerts(); len(open) != 0 {
		t.Fatalf("still open %+v", open)
	}
}
