package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1478: every restore a customer can ask for is done as it was asked, or refused before anything starts with
// what to choose instead.

// askedRestore asks for req as a request does: first the check, then the resolving that the job begins with.
type askedRestore func(t *testing.T, req domain.RestoreRequest, running bool) error

const askedSegment = "000000010000000000000006"

func askedOfPostgres(documentDB bool) askedRestore {
	return func(t *testing.T, req domain.RestoreRequest, running bool) error {
		t.Helper()
		db := &sourceDatabase{MockClient: k8s.NewMockClient(), targetPassed: "t", segment: askedSegment, archived: []string{askedSegment}}
		asleep := map[string]string{}
		if !running {
			asleep["cnpg.io/hibernation"] = "on"
		}
		runningSource(db.MockClient, "src-postgres-1", asleep)
		db.PodReady["org-src/src-postgres-1"] = true
		withSourceBackup(db.MockClient, cnpgBackup(sourceBackupName, "src-postgres", "completed", "20260928T000000"))
		guard := newTestArchiveGuard(db, time.Minute)
		if req.TargetTime != nil && req.TargetTime.After(guard.now()) {
			db.targetPassed = "f"
		}
		adapter := newRestoreReadyAdapter(t, db.MockClient, &fakeRegistrar{})
		adapter.SetRestoreTargetGuard(guard)
		adapter.SetClock(guard.now)
		source := backedUpSource()
		source.DocumentDB = documentDB
		if err := adapter.CheckRestoreTarget(t.Context(), source, req); err != nil {
			if len(db.commands) != 0 {
				t.Errorf("the check asked the database: %v", db.commands)
			}
			return err
		}
		var err error
		if req.InPlace() {
			_, err = adapter.InPlaceRecoveryTarget(t.Context(), source, req)
		} else {
			_, err = adapter.Restore(t.Context(), source, req)
		}
		switched := strings.Contains(strings.Join(db.commands, " "), "pg_switch_wal()")
		if wanted := running && req.TargetTime != nil && db.targetPassed == "t"; switched != wanted {
			t.Errorf("the log was closed: %v, want %v", switched, wanted)
		}
		return err
	}
}

// askedOfMySQL has its changes saved until 13:00, which is now.
func askedOfMySQL(t *testing.T, req domain.RestoreRequest, _ bool) error {
	t.Helper()
	lab := newMySQLShipLab(t)
	lab.ship(t)
	if err := lab.adapter.CheckRestoreTarget(t.Context(), lab.source, req); err != nil {
		return err
	}
	_, err := lab.adapter.InPlaceRecoveryTarget(t.Context(), lab.source, req)
	return err
}

func TestEveryRestoreIsDoneAsAskedOrRefused(t *testing.T) {
	const notYet, latest = "has not come yet", "2026-10-11T13:00:00Z"
	postgresNow := time.Date(2026, 9, 28, 3, 0, 0, 0, time.UTC)
	for engine, e := range map[string]struct {
		ask askedRestore
		now time.Time
		// refused is what a time that is not saved is answered with, hour and seconds ahead.
		hourAhead, secondsAhead string
		// early is an error of the job, not of the check.
		secondsAheadInJob error
	}{
		"postgres":   {askedOfPostgres(false), postgresNow, notYet, "", ErrRestoreTargetInFuture},
		"documentdb": {askedOfPostgres(true), postgresNow, notYet, "", ErrRestoreTargetInFuture},
		"mysql":      {askedOfMySQL, at(13, 0), latest, latest, nil},
	} {
		for _, mode := range []string{domain.RestoreModeInPlace, domain.RestoreModeNewProject} {
			t.Run(engine+" "+mode, func(t *testing.T) {
				request := func(from time.Duration) domain.RestoreRequest {
					return domain.RestoreRequest{Mode: mode, NewProjectName: "dst", TargetProjectID: "dst", TargetTime: zoned(e.now.Add(from))}
				}
				newest := request(0)
				newest.TargetTime = nil
				for name, done := range map[string]domain.RestoreRequest{
					"the newest backup": newest, "one minute ago": request(-time.Minute), "half an hour ago": request(-30 * time.Minute),
				} {
					if err := e.ask(t, done, true); err != nil {
						t.Errorf("%s: %v", name, err)
					}
				}
				requireRefusedPosition(t, "in an hour", e.ask(t, request(time.Hour), true), e.hourAhead)
				requireRefusedPosition(t, "in an hour, stopped", e.ask(t, request(time.Hour), false), e.hourAhead)
				if err := e.ask(t, request(-30*time.Minute), false); err != nil {
					t.Errorf("half an hour ago, stopped: %v", err)
				}
				soon := e.ask(t, request(30*time.Second), true)
				if e.secondsAheadInJob == nil {
					requireRefusedPosition(t, "in 30 seconds", soon, e.secondsAhead)
				} else if !errors.Is(soon, e.secondsAheadInJob) {
					t.Errorf("in 30 seconds: %v, want the database's own clock to decide", soon)
				}
			})
		}
	}
}

// Nobody knows how far a stopped database's log reaches, so a restore that ran out of it says what to choose.
func TestATimeTheLogDoesNotReachSaysWhatToChoose(t *testing.T) {
	if said := ErrRestoreTargetNotReached.Error(); !strings.Contains(said, "choose an earlier time, or a backup") {
		t.Errorf("says %q", said)
	}
}

// From one minute ahead on a time is refused at once, in any zone; below that the database's clock decides.
func TestATimeToComeIsRefusedFromOneMinuteAhead(t *testing.T) {
	now := time.Date(2026, 9, 28, 3, 0, 0, 0, time.UTC)
	adapter, _ := inPlaceAdapter(t, "completed")
	adapter.SetClock(func() time.Time { return now })
	for ahead, refused := range map[time.Duration]bool{-time.Second: false, time.Minute - time.Millisecond: false, time.Minute: true} {
		req := domain.RestoreRequest{TargetTime: zoned(now.Add(ahead).In(time.FixedZone("west", -5*3600)))}
		if err := adapter.CheckRestoreTarget(context.Background(), backedUpSource(), req); errors.Is(err, ErrRestoreTargetInvalid) != refused {
			t.Errorf("%s ahead: %v", ahead, err)
		}
	}
}
