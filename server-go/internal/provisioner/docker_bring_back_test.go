package provisioner

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func (f *fakeEngine) RemoveContainerKeepingData(ctx context.Context, id string) error {
	f.mu.Lock()
	f.calls = append(f.calls, "keepdata:"+id)
	f.mu.Unlock()
	return f.RemoveContainer(ctx, id)
}

func pausedProject(documentDB bool) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: "shop-1a2b", DBType: domain.PostgreSQL, DocumentDB: documentDB,
		PostgresVersion: "17", DatabaseName: "app", Username: "app_owner", Namespace: "gone-container"}
}

func (f *fakeEngine) holding(names ...string) *fakeEngine {
	for _, name := range names {
		_ = f.CreateVolume(context.Background(), name, "shop-1a2b")
	}
	return f
}

// EXC-1273: a database whose stopped container was removed by hand is set up again over its data volume.
func TestBringBackCreatesTheRemovedContainerOverItsDataVolume(t *testing.T) {
	for name, documentDB := range map[string]bool{"postgres": false, "documentdb": true} {
		t.Run(name, func(t *testing.T) {
			volume := DataVolumeNames("shop-1a2b")[1]
			engine := newFakeEngine().holding(volume)
			id, err := NewDockerPostgreSQLProvisioner(engine).BringBack(context.Background(), pausedProject(documentDB), testTier)
			database := DatabaseContainerName("shop-1a2b")
			if err != nil || id != database {
				t.Fatalf("id %q: %v", id, err)
			}
			assertBroughtBack(t, engine, volume, documentDB)
		})
	}
}

func assertBroughtBack(t *testing.T, engine *fakeEngine, volume string, documentDB bool) {
	t.Helper()
	database := DatabaseContainerName("shop-1a2b")
	spec := engine.specs[database]
	if spec.DataVolumeName != volume || spec.Project != "shop-1a2b" || spec.DataVolume == "" || len(spec.Cmd) == 0 {
		t.Fatalf("spec %+v", spec)
	}
	seeded, started := engine.indexOf("copy:"+database), engine.indexOf("start:"+database)
	if seeded < 0 || started < seeded {
		t.Fatalf("the WAL archive directory comes before the start: %v", engine.calls)
	}
	if gateway := engine.indexOf("create:"+DocumentDBGatewayName("shop-1a2b")) >= 0; gateway != documentDB {
		t.Fatalf("gateway made %v: %v", gateway, engine.calls)
	}
}

func TestBringBackLeavesWhatNeedsNoBringingBack(t *testing.T) {
	name := DatabaseContainerName("shop-1a2b")
	present := newFakeEngine().holding(DataVolumeNames("shop-1a2b")[0])
	present.containers[name] = &fakeContainer{}
	for label, engine := range map[string]*fakeEngine{"container there": present} {
		inst := pausedProject(false)
		if label == "container there" {
			inst.Namespace = name
		}
		id, err := NewDockerPostgreSQLProvisioner(engine).BringBack(context.Background(), inst, testTier)
		if err != nil || id != "" || slices.ContainsFunc(engine.calls, func(c string) bool { return strings.HasPrefix(c, "create:") }) {
			t.Errorf("%s: id %q err %v calls %v", label, id, err, engine.calls)
		}
	}
}

func TestBringBackGuessesNoVolume(t *testing.T) {
	names := DataVolumeNames("shop-1a2b")
	engine := newFakeEngine().holding(names[0], names[1])
	if _, err := NewDockerPostgreSQLProvisioner(engine).BringBack(context.Background(), pausedProject(false), testTier); err == nil {
		t.Fatal("two volumes: which holds the database is unknown")
	}
}

func TestBringBackThatFailsKeepsTheData(t *testing.T) {
	volume := DataVolumeNames("shop-1a2b")[0]
	engine := newFakeEngine().holding(volume)
	engine.failOn = "start:" + DatabaseContainerName("shop-1a2b")
	if _, err := NewDockerPostgreSQLProvisioner(engine).BringBack(context.Background(), pausedProject(false), testTier); err == nil {
		t.Fatal("want the start's failure")
	}
	if engine.indexOf("keepdata:") < 0 || !engine.volumes[volume] || len(engine.containers) != 0 {
		t.Fatalf("calls %v, volumes %v", engine.calls, engine.volumes)
	}
}

// A bring-back cut short after the create, or before the new id was recorded, leaves the row naming a
// container that is gone: the next resume takes the one standing under the project's name.
func TestBringBackAdoptsTheContainerAnEarlierOneMade(t *testing.T) {
	name := DatabaseContainerName("shop-1a2b")
	volume := DataVolumeNames("shop-1a2b")[0]
	engine := newFakeEngine().holding(volume)
	engine.containers[name] = &fakeContainer{}
	id, err := NewDockerPostgreSQLProvisioner(engine).BringBack(context.Background(), pausedProject(false), testTier)
	if err != nil || id != name {
		t.Fatalf("id %q: %v", id, err)
	}
	seeded, started := engine.indexOf("copy:"+name), engine.indexOf("start:"+name)
	if seeded < 0 || started < seeded || engine.indexOf("create:") >= 0 {
		t.Fatalf("calls %v", engine.calls)
	}
}

// A container that was not made now is never removed: its data may be in an unnamed volume.
func TestBringBackNeverRemovesAContainerItAdopts(t *testing.T) {
	name := DatabaseContainerName("shop-1a2b")
	engine := newFakeEngine().holding(DataVolumeNames("shop-1a2b")[0])
	engine.containers[name] = &fakeContainer{}
	engine.failOn = "start:" + name
	if _, err := NewDockerPostgreSQLProvisioner(engine).BringBack(context.Background(), pausedProject(false), testTier); err == nil {
		t.Fatal("want the start's failure")
	}
	if _, there := engine.containers[name]; !there || engine.indexOf("remove:") >= 0 {
		t.Fatalf("calls %v", engine.calls)
	}
}

// The operator has to know which volumes to look at.
func TestTwoDataVolumesAreNamed(t *testing.T) {
	names := DataVolumeNames("shop-1a2b")
	engine := newFakeEngine().holding(names[0], names[1])
	_, err := NewDockerPostgreSQLProvisioner(engine).BringBack(context.Background(), pausedProject(false), testTier)
	if err == nil || !strings.Contains(err.Error(), names[0]) || !strings.Contains(err.Error(), names[1]) {
		t.Fatalf("got %v", err)
	}
	_, err = CreateOnNewDataVolume(context.Background(), engine, ContainerSpec{Project: "shop-1a2b"})
	if !errors.Is(err, ErrDataVolumesTaken) || !strings.Contains(err.Error(), names[0]) {
		t.Fatalf("got %v", err)
	}
}

// A database set up again over its data may have to recover first, far longer than a new one takes to
// start. Giving up removes the container, and the next try would start the recovery over.
func TestBringBackWaitsForARecoveryLongerThanAFirstStart(t *testing.T) {
	engine := newFakeEngine().holding(DataVolumeNames("shop-1a2b")[0])
	probes := 0
	engine.execCode = func(_ string, cmd []string) int {
		if cmd[0] != pgIsReadyTool {
			return 0
		}
		probes++
		if probes < 90 {
			return 1
		}
		return 0
	}
	p := NewDockerPostgreSQLProvisioner(engine)
	now := time.Unix(0, 0)
	p.SetStartPoller(Poller{Interval: time.Second, Timeout: startTotalLimit,
		Now: func() time.Time { return now },
		After: func(d time.Duration) <-chan time.Time {
			now = now.Add(d)
			c := make(chan time.Time, 1)
			c <- now
			return c
		}})
	if _, err := p.BringBack(context.Background(), pausedProject(false), testTier); err != nil {
		t.Fatalf("gave up after %d probes: %v", probes, err)
	}
}

// EXC-1288: with the container gone and no data volume (an earlier database has none) there is nothing to
// start from, and that is said.
func TestBringBackWithNoDataVolumeSaysTheDataIsGone(t *testing.T) {
	engine := newFakeEngine()
	id, err := NewDockerPostgreSQLProvisioner(engine).BringBack(context.Background(), pausedProject(false), testTier)
	if id != "" || !errors.Is(err, domain.ErrDatabaseDataGone) {
		t.Fatalf("id %q err %v", id, err)
	}
}
