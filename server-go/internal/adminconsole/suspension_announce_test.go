package adminconsole

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// recordingAnnouncer notes each project it is told about, and what the guard's
// generation and the apps looked like at that moment.
type recordingAnnouncer struct {
	projects []string
	fail     map[string]error
	// pausedWhenTold is how many apps were already stopped at the first call.
	pausedWhenTold int
	control        *fakeControl
}

func (r *recordingAnnouncer) AnnounceSuspensionChange(_ context.Context, projectID string) error {
	if len(r.projects) == 0 && r.control != nil {
		r.pausedWhenTold = len(r.control.paused)
	}
	r.projects = append(r.projects, projectID)
	return r.fail[projectID]
}

func TestSuspendAnnouncesEveryProjectBeforeTheAppsAreStopped(t *testing.T) {
	svc, _, control, _ := newSuspensionFixture()
	announcer := &recordingAnnouncer{control: control}
	svc.SetAnnouncer(announcer)

	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"}); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if want := []string{"p1", "p2"}; !reflect.DeepEqual(announcer.projects, want) {
		t.Fatalf("announced %v, want %v", announcer.projects, want)
	}
	if announcer.pausedWhenTold != 0 {
		t.Fatalf("%d apps were stopped before the engine was told: a slow stop must not delay the refusal", announcer.pausedWhenTold)
	}
}

func TestUnsuspendAnnouncesEveryProject(t *testing.T) {
	svc, _, _, _ := newSuspensionFixture()
	announcer := &recordingAnnouncer{}
	svc.SetAnnouncer(announcer)
	if _, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"}); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	announcer.projects = nil

	if _, err := svc.Unsuspend(context.Background(), admin, "victim", "appealed"); err != nil {
		t.Fatalf("Unsuspend: %v", err)
	}
	if want := []string{"p1", "p2"}; !reflect.DeepEqual(announcer.projects, want) {
		t.Fatalf("announced %v after the unsuspend, want %v", announcer.projects, want)
	}
}

func TestAFailedAnnouncementIsReportedAndStopsNothingElse(t *testing.T) {
	svc, store, control, _ := newSuspensionFixture()
	announcer := &recordingAnnouncer{fail: map[string]error{"p1": errors.New("bus down")}}
	svc.SetAnnouncer(announcer)

	result, err := svc.Suspend(context.Background(), admin, "victim", Reason{Text: "proxy abuse"})
	if err != nil {
		t.Fatalf("a failed announcement must not fail the suspension: %v", err)
	}
	if store.users["victim"].Active || len(control.paused) != 2 {
		t.Fatalf("the suspension and the pause must stand: active=%v paused=%v", store.users["victim"].Active, control.paused)
	}
	if len(announcer.projects) != 2 {
		t.Fatalf("the other project must still be announced: %v", announcer.projects)
	}
	if len(result.ServingFailed) != 1 || result.ServingFailed[0].ProjectID != "p1" || result.ServingFailed[0].Step != announceStepName {
		t.Fatalf("ServingFailed = %+v", result.ServingFailed)
	}
}

// guardProbe is what the engine's re-read is: a serving check on a guard that
// cached the project as healthy before the suspension.
type guardProbe struct {
	guard *orgguard.Guard
	seen  []error
}

func (g *guardProbe) AnnounceSuspensionChange(ctx context.Context, projectID string) error {
	g.seen = append(g.seen, g.guard.CheckServing(ctx, projectID))
	return nil
}

func TestTheGuardsAreInvalidatedBeforeTheEngineIsTold(t *testing.T) {
	ctx := context.Background()
	instances := fakestore.NewInstances()
	instances.Items["p1"] = &domain.DatabaseInstance{ProjectID: "p1", OrgID: "o1", OwnerID: "victim"}
	suspended := map[string]bool{}
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return maps.Clone(suspended), nil
	}).WithServingTTL(time.Hour)
	if err := guard.CheckServing(ctx, "p1"); err != nil {
		t.Fatalf("healthy org: %v", err)
	}
	suspended["o1"] = true

	svc, _, _, _ := newSuspensionFixture()
	probe := &guardProbe{guard: guard}
	svc.SetAnnouncer(probe)
	if _, err := svc.Suspend(ctx, admin, "victim", Reason{Text: "proxy abuse"}); err != nil {
		t.Fatalf("Suspend: %v", err)
	}
	if len(probe.seen) == 0 || !errors.Is(probe.seen[0], orgguard.ErrOrgSuspended) {
		t.Fatalf("the re-read after the announcement saw %v: a cache from before the suspension answered", probe.seen)
	}
}
