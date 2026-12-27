package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// stepAt is the first step holding part, -1 when none does.
func stepAt(steps []string, part string) int {
	for i, step := range steps {
		if strings.Contains(step, part) {
			return i
		}
	}
	return -1
}

const (
	eventsOffStep = "SET GLOBAL event_scheduler = OFF;\n"
	opensStep     = "SET GLOBAL read_only = OFF"
	replayStep    = "mysqlbinlog"
)

func inPlaceWithTail(t *testing.T, lab *mysqlShipLab) {
	t.Helper()
	target, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, domain.RestoreRequest{TargetTime: zoned(at(12, 30))})
	if err != nil {
		t.Fatalf("InPlaceRecoveryTarget: %v", err)
	}
	lab.pods.steps = nil
	if err := lab.adapter.ReplaceDatabase(context.Background(), lab.source, target); err != nil {
		t.Fatalf("ReplaceDatabase: %v", err)
	}
}

// intoANewProject restores past the last backup into a new project.
func intoANewProject(t *testing.T, lab *mysqlShipLab) {
	t.Helper()
	lab.restoreReady(t)
	lab.pods.steps = nil
	if _, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(12, 45))})); err != nil {
		t.Fatalf("Restore: %v", err)
	}
}

// An event of the customer's must not fire between the server taking writes and the replay (REV1260S).
func TestEventsAreOffBeforeARestoredServerTakesWrites(t *testing.T) {
	for way, restore := range map[string]func(*testing.T, *mysqlShipLab){"in place": inPlaceWithTail, "new project": intoANewProject} {
		t.Run(way, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.ship(t)
			restore(t, lab)
			off, opens, replay := stepAt(lab.pods.steps, eventsOffStep), stepAt(lab.pods.steps, opensStep), stepAt(lab.pods.steps, replayStep)
			if off < 0 || opens < off || replay < opens {
				t.Fatalf("events off at %d, writes open at %d, replay at %d", off, opens, replay)
			}
			if !strings.Contains(lab.pods.steps[replay], "\nevents='ON'\n") {
				t.Errorf("the script was not told the scheduler was ON")
			}
		})
	}
}

// A scheduler that was not ON is never switched, and the script is told what it was.
func TestASchedulerThatWasNotOnIsLeftAlone(t *testing.T) {
	for _, was := range []string{"OFF", "DISABLED"} {
		t.Run(was, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.ship(t)
			lab.pods.scheduler = was
			inPlaceWithTail(t, lab)
			if at := stepAt(lab.pods.steps, "SET GLOBAL event_scheduler = "); at >= 0 && !strings.Contains(lab.pods.steps[at], replayStep) {
				t.Errorf("switched: %q", lab.pods.steps[at])
			}
			replay := stepAt(lab.pods.steps, replayStep)
			if replay < 0 || !strings.Contains(lab.pods.steps[replay], "\nevents='"+was+"'\n") {
				t.Errorf("the script was not told the scheduler was %s", was)
			}
		})
	}
}

// A server that does not say what its scheduler is stays closed: nothing could put it back.
func TestAServerThatDoesNotSayWhetherItRunsEventsIsNotOpened(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.ship(t)
	target, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, domain.RestoreRequest{TargetTime: zoned(at(12, 30))})
	if err != nil {
		t.Fatalf("InPlaceRecoveryTarget: %v", err)
	}
	lab.pods.scheduler, lab.pods.steps = "perhaps'; rm -rf /", nil
	err = lab.adapter.ReplaceDatabase(context.Background(), lab.source, target)
	if err == nil || !strings.Contains(err.Error(), "events") {
		t.Fatalf("err %v", err)
	}
	if stepAt(lab.pods.steps, opensStep) >= 0 || len(lab.pods.replays) != 0 {
		t.Errorf("opened or replayed: %q", lab.pods.steps)
	}
}

// A new project with a replay to come is closed to the customer until the replay has ended, as in place is; one
// MOCO restores alone is not.
func TestANewProjectWithAReplayIsAdmittedOnlyAfterIt(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.ship(t)
	lab.restoreReady(t)
	lab.pods.steps = nil
	var shutAtReplay bool
	lab.pods.onReplay = func() {
		cluster := lab.mock.CRDs[restoredNS+"/"+k8s.MySQLClusterName(domain.NewInfraNames(restoredProject))]
		shutAtReplay = cluster != nil && k8s.ShutForRestore(cluster)
	}
	if _, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(12, 45))})); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if !shutAtReplay {
		t.Error("the cluster was not shut while the replay ran")
	}
	if k8s.ShutForRestore(lab.mock.CRDs[restoredNS+"/"+k8s.MySQLClusterName(domain.NewInfraNames(restoredProject))]) {
		t.Error("the restored project was left shut")
	}
	if stepAt(lab.pods.steps, mysqlStopWritesSQL) < stepAt(lab.pods.steps, replayStep) {
		t.Error("writes were not closed again for MOCO after the replay")
	}
}

// fakeOpening answers openForReplay's batches, refusing the one that holds failing, and keeps what was asked.
func fakeOpening(failing string, asked *[]string) mysqlRunner {
	return func(_ context.Context, statements string) (string, error) {
		*asked = append(*asked, statements)
		if strings.Contains(statements, failing) && (strings.HasPrefix(failing, "KILL") == strings.HasPrefix(statements, "KILL")) {
			return "", errOpeningRefused
		}
		switch {
		case statements == mysqlSchedulerSQL:
			return "ON\n", nil
		case strings.HasPrefix(statements, mysqlSchedulerOffSQL):
			return "KILL 7;\nKILL 8;\n", nil
		}
		return "0\n", nil
	}
}

var errOpeningRefused = errors.New("refused")

// The server is opened only once events are known to be off.
func TestOpeningForAReplayStopsWhereEventsCannotBeSwitchedOff(t *testing.T) {
	for name, failing := range map[string]string{
		"the scheduler cannot be read":         "SELECT @@GLOBAL.event_scheduler",
		"the scheduler cannot be switched off": "event_scheduler = OFF",
		"writes cannot be opened":              opensStep,
	} {
		t.Run(name, func(t *testing.T) {
			var asked []string
			if _, err := openForReplay(context.Background(), fakeOpening(failing, &asked)); !errors.Is(err, errOpeningRefused) {
				t.Fatalf("err %v, asked %q", err, asked)
			}
		})
	}
}

// An event that ended before its KILL changes nothing.
func TestOpeningForAReplayGoesOnWhereARunningEventIsGoneBeforeItsKill(t *testing.T) {
	var asked []string
	events, err := openForReplay(context.Background(), fakeOpening("KILL 7;\n", &asked))
	if err != nil || events != "ON" || !slices.Contains(asked, "KILL 8;\n") {
		t.Fatalf("events %q, err %v, asked %q", events, err, asked)
	}
}
