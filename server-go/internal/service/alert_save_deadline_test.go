package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type deadlineStore struct {
	AlertStore
	bounded []bool
}

func (d *deadlineStore) SaveAlert(ctx context.Context, _ *domain.Alert) error {
	_, ok := ctx.Deadline()
	d.bounded = append(d.bounded, ok)
	return nil
}

// EXC-1376: the caller may put a limit on a save. Every other save has none: an alert that is raised only
// once must not be lost, with its mail, because the table was slow.
func TestOnlyASaveWithALimitGivesUp(t *testing.T) {
	alerts, store := NewAlertingService(t.TempDir()), &deadlineStore{}
	alerts.SetStore(store)
	limited, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	build := func() domain.Alert { return domain.Alert{ID: "a1"} }

	alerts.AddAlert(domain.Alert{ID: "a1", Metric: "m"})
	alerts.TrackAmong(nil, "", "m", true, build)
	alerts.TrackAmongWithin(limited, nil, "", "m", true, build)
	alerts.TrackAmongWithin(limited, []domain.Alert{{ID: "a1", Metric: "m"}}, "", "m", false, build)

	if want := []bool{false, false, true, true}; !slices.Equal(store.bounded, want) {
		t.Errorf("saves with a limit: %v, want %v", store.bounded, want)
	}
}
