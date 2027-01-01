package service

import (
	"context"
	"encoding/binary"
	"errors"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// loggedChange is one change of a log, its times counted from the backup the log follows.
type loggedChange struct {
	// bears is the time its events bear, made when it was committed.
	bears, made time.Duration
	// behind is how much later the server that wrote the log committed it.
	behind time.Duration
	kind   byte
	size   int
}

const (
	kindRotate = 4
	kindTagged = 42
)

func logSince(base time.Time, changes []loggedChange) []byte {
	log := []byte{0xfe, 'b', 'i', 'n'}
	for _, change := range changes {
		event := func(kind byte, body []byte) {
			header := make([]byte, 19)
			binary.LittleEndian.PutUint32(header, uint32(base.Add(change.bears).Unix()))
			header[4] = kind
			binary.LittleEndian.PutUint32(header[9:], uint32(19+len(body)))
			log = append(append(log, header...), body...)
		}
		if change.kind != 0 {
			event(change.kind, make([]byte, 60))
		}
		if change.kind == kindRotate {
			continue
		}
		if change.kind == 0 {
			micros := func(when time.Duration) uint64 { return uint64(base.Add(when).Unix()) * 1_000_000 }
			body := make([]byte, 64)
			binary.LittleEndian.PutUint64(body[42:], micros(change.made+change.behind)|1<<55)
			binary.LittleEndian.PutUint64(body[49:], micros(change.made))
			event(33, body[:56])
		}
		rows := make([]byte, max(change.size, 10))
		rows[6] = 1
		event(31, rows)
	}
	return log
}

// replayPath is one way a log is replayed: ask makes a project whose backup at base is followed by log and has it
// restored to wanted. It tells whether anything was created or removed.
type replayPath struct {
	name string
	base time.Time
	ask  func(t *testing.T, log []byte, wanted time.Time) (bool, error)
}

// replayPaths has the store give the dates dated says; without it each object is as old as its run.
func replayPaths(dated ...func(key string) time.Time) []replayPath {
	date := storeDates(dated)
	ctx := context.Background()
	wantedAt := func(when time.Time) domain.RestoreRequest { return domain.RestoreRequest{TargetTime: zoned(when)} }
	operator := func(t *testing.T, log []byte) *mysqlAdapterLab {
		lab := newMySQLAdapterLab(t, sourceKeys()...)
		lab.restoreReady(t)
		lab.sourceMemory(t, "1Gi")
		lab.files.dated = date
		lab.files.put(k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))+bigRunKey, mocoBinlogs(t, log))
		return lab
	}
	host := func(t *testing.T, log []byte) *hostBackupFixture {
		f := newHostBackupFixture(t)
		f.store.dated = date
		if _, err := f.adapter.TriggerManual(ctx, f.inst); err != nil {
			t.Fatal(err)
		}
		f.tick(time.Hour)
		if _, err := f.adapter.RunScheduled(ctx, f.inst); err != nil {
			t.Fatal(err)
		}
		f.adapter.SetProjectRegistrar(&fakeRegistrar{store: f.adapter.instances})
		f.adapter.SetDatabaseProbe(alwaysAnswers{})
		f.adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Free,
			Config: config.TierConfig{Instances: 1, Memory: "512Mi", CPU: "1", StorageSize: "5Gi"}}})
		f.storeBinlog(t, "binlog.000006", log)
		return f
	}
	return []replayPath{
		{"the operator's replay, new project", at(6, 0), func(t *testing.T, log []byte, wanted time.Time) (bool, error) {
			lab := operator(t, log)
			_, err := lab.adapter.Restore(ctx, lab.source, restoreRequest(wantedAt(wanted)))
			return lab.mock.Namespaces[restoredNS], err
		}},
		{"the operator's replay, in place", at(6, 0), func(t *testing.T, log []byte, wanted time.Time) (bool, error) {
			lab := operator(t, log)
			_, err := lab.adapter.InPlaceRecoveryTarget(ctx, lab.source, wantedAt(wanted))
			return err == nil, err
		}},
		{"the operator's replay, before the database is removed", at(6, 0), func(t *testing.T, log []byte, wanted time.Time) (bool, error) {
			lab := operator(t, log)
			err := lab.adapter.ReplaceDatabase(ctx, lab.source, map[string]interface{}{"restorePoint": wanted.Format(time.RFC3339), "askedTime": true})
			return slices.ContainsFunc(lab.mock.Calls, func(call string) bool { return strings.HasPrefix(call, "Delete") }), err
		}},
		{"the platform's replay, new project", at(12, 0), func(t *testing.T, log []byte, wanted time.Time) (bool, error) {
			lab := newMySQLShipLab(t)
			lab.files.dated = date
			lab.restoreReady(t)
			lab.ship(t)
			lab.files.put(lab.shipped()+"binlog.000004.gz", packedLog(string(log)))
			_, err := lab.adapter.Restore(ctx, lab.source, restoreRequest(wantedAt(wanted)))
			return lab.mock.Namespaces[restoredNS], err
		}},
		{"a single host, new project", at(10, 0), func(t *testing.T, log []byte, wanted time.Time) (bool, error) {
			f := host(t, log)
			_, err := f.adapter.Restore(ctx, f.inst, domain.RestoreRequest{NewProjectName: "copy", TargetProjectID: "copy", TargetTime: zoned(wanted)})
			_, created := f.engine.containers["excalibase-copy-mysql"]
			return created, err
		}},
		{"a single host, in place", at(10, 0), func(t *testing.T, log []byte, wanted time.Time) (bool, error) {
			f := host(t, log)
			_, err := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, wantedAt(wanted))
			return err == nil, err
		}},
	}
}

var namedTime = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ`)

// requireLostRefusal has err refuse a point that would lose changes and name exactly the times named.
func requireLostRefusal(t *testing.T, err error, base time.Time, named ...time.Duration) []time.Time {
	t.Helper()
	var refusal *RestoreTargetError
	if !errors.As(err, &refusal) || !strings.Contains(refusal.Message, "changes made before that time would be missing, so nothing was changed") {
		t.Fatalf("err %v", err)
	}
	if len(refusal.Message) > 200 {
		t.Errorf("the API cuts these %d bytes: %s", len(refusal.Message), refusal.Message)
	}
	for _, way := range []string{"You can restore ", "exactly a backup", "take a backup now and restore that"} {
		if !strings.Contains(refusal.Message, way) {
			t.Errorf("%q does not say %q", refusal.Message, way)
		}
	}
	times := []time.Time{}
	for _, text := range namedTime.FindAllString(refusal.Message, -1) {
		when, err := time.Parse(time.RFC3339, text)
		if err != nil {
			t.Fatal(err)
		}
		times = append(times, when)
	}
	want := []time.Time{}
	for _, when := range named {
		want = append(want, base.Add(when))
	}
	if !slices.EqualFunc(times, want, time.Time.Equal) {
		t.Fatalf("%q names %v, want %v", refusal.Message, times, want)
	}
	return times
}

// A restore to a time that every change made before it can be replayed for goes ahead.
func TestMySQLRestoreAllowsAPointThatLosesNothing(t *testing.T) {
	const m = time.Minute
	for _, tc := range []struct {
		name    string
		changes []loggedChange
		wanted  time.Duration
	}{
		{"in order", []loggedChange{{bears: 10 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}, {bears: 40 * m, made: 40 * m}}, 30 * m},
		{"a change that took long", []loggedChange{{bears: 10 * m, made: 28 * m}, {bears: 29 * m, made: 29 * m}}, 30 * m},
		{"an earlier time", []loggedChange{{bears: 10*m - day, made: 10 * m}, {bears: 11 * m, made: 11 * m}}, 30 * m},
		{"a tagged change", []loggedChange{{bears: 10 * m, made: 10 * m}, {bears: 50 * m, kind: kindTagged}, {bears: 51 * m, made: 51 * m}}, 30 * m},
		{"a copy behind its server", []loggedChange{{bears: 10 * m, made: 10 * m, behind: 5 * m}, {bears: 11 * m, made: 11 * m, behind: 5 * m}}, 30 * m},
		{"a log closed long after its last change", []loggedChange{{bears: 10 * m, made: 10 * m}, {bears: 35 * m, kind: kindRotate}, {bears: 40 * m, made: 40 * m}}, 30 * m},
		{"a later time after the point", []loggedChange{{bears: 10 * m, made: 10 * m}, {bears: day, made: 31 * m}, {bears: 32 * m, made: 32 * m}}, 30 * m},
		{"changes the backup holds", []loggedChange{{bears: -10 * m, made: -10 * m}, {bears: -9 * m, made: -9 * m}, {bears: 10 * m, made: 10 * m}}, 30 * m},
	} {
		for _, path := range replayPaths() {
			t.Run(tc.name+"/"+path.name, func(t *testing.T) {
				if _, err := path.ask(t, logSince(path.base, tc.changes), path.base.Add(tc.wanted)); err != nil {
					t.Fatalf("an honest restore: %v", err)
				}
			})
		}
	}
}

// requireRefused has the path refuse wanted, touching nothing, and accept each time the refusal names.
func (p replayPath) requireRefused(t *testing.T, log []byte, wanted time.Duration, named ...time.Duration) {
	t.Helper()
	touched, err := p.ask(t, log, p.base.Add(wanted))
	times := requireLostRefusal(t, err, p.base, named...)
	if touched {
		t.Error("something was created or removed")
	}
	for _, when := range times {
		if _, err := p.ask(t, log, when); err != nil {
			t.Errorf("the named time %s: %v", when, err)
		}
	}
}

// A restore that would end without a change committed before its point is refused before anything is touched,
// wherever the changes are replayed. Every time the refusal names is accepted by the same call.
func TestMySQLRestoreRefusesAPointThatWouldLoseChanges(t *testing.T) {
	const m, s = time.Minute, time.Second
	for _, tc := range []struct {
		name    string
		changes []loggedChange
		wanted  time.Duration
		named   []time.Duration
	}{
		{"a much later time", []loggedChange{{bears: day, made: 10 * m}, {bears: 11 * m, made: 11 * m}}, 30 * m, []time.Duration{10 * m}},
		{"a later time within reach", []loggedChange{{bears: 20 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}}, 15 * m, []time.Duration{10 * m, 20*m + s}},
		{"a clock put back", []loggedChange{{bears: 25 * m, made: 25 * m}, {bears: 10 * m, made: 10 * m}}, 20 * m, []time.Duration{10 * m, 25*m + s}},
		{"a copy behind whose log was closed", []loggedChange{{bears: 8 * m, made: 8 * m, behind: 5 * m}, {bears: 14 * m, kind: kindRotate},
			{bears: 10 * m, made: 10 * m, behind: 5 * m}}, 12 * m, []time.Duration{10 * m, 14*m + s}},
		{"a change made before the backup that it does not hold", []loggedChange{{bears: day, made: -m, behind: 2 * m}, {bears: 11 * m, made: 11 * m}}, 30 * m, nil},
		// By their times alone these look like changes the backup holds.
		{"a clock put back to before the backup", []loggedChange{{bears: day, made: -50 * m}, {bears: -49 * m, made: -49 * m}, {bears: -48 * m, made: -48 * m}}, 30 * m, nil},
	} {
		for _, path := range replayPaths() {
			t.Run(tc.name+"/"+path.name, func(t *testing.T) {
				path.requireRefused(t, logSince(path.base, tc.changes), tc.wanted, tc.named...)
			})
		}
	}
}

// savedByTheOperator is the safety backup of an in-place restore: with it the operator saves log for the backup before.
func (lab *mysqlAdapterLab) savedByTheOperator(t *testing.T, log []byte) {
	t.Helper()
	prefix := k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))
	lab.files.put(prefix+"20261011-120000/"+k8s.MOCOBinlogFile, mocoBinlogs(t, log))
	lab.files.put(prefix+"20261011-133000/dump.tar", []byte("safety"))
	lab.files.keys = append(lab.files.keys, prefix+"20261011-120000/"+k8s.MOCOBinlogFile, prefix+"20261011-133000/dump.tar")
}

// requireRefusedUntouched has err refuse the restore for a change made then, tell the customer so, and leave the
// database alone.
func (lab *mysqlShipLab) requireRefusedUntouched(t *testing.T, err error, base time.Time, made time.Duration) {
	t.Helper()
	if !errors.Is(err, ErrDatabaseNotReplaced) {
		t.Fatalf("err %v", err)
	}
	named := []time.Duration{}
	// In the first seconds after a backup no time is offered.
	if made > storeClockSlack {
		named = append(named, made)
	}
	requireLostRefusal(t, err, base, named...)
	if said := notStartedWords(err); !strings.Contains(said, "exactly a backup") {
		t.Errorf("the customer reads only %q", said)
	}
	lab.requireUntouched(t)
}

// In place on the cluster the shipped files are not what is replayed: they hold changes the backup holds, which the
// operator does not save. Such a change does not refuse a restore; what is really replayed is judged before the
// database is removed.
func TestMySQLInPlaceLeavesChangesOfTheBackupToTheSecondLook(t *testing.T) {
	const m = time.Minute
	after := []loggedChange{{bears: 10 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}, {bears: 40 * m, made: 40 * m}}
	base := at(12, 0)
	for _, tc := range []struct {
		name            string
		later           loggedChange
		first, replaced bool
		// saved is what the operator saves of it.
		saved []loggedChange
	}{
		{"the backup holds it", loggedChange{bears: day, made: -10 * m}, true, true, after},
		{"made as the backup began", loggedChange{bears: day, made: 2 * time.Second}, true, true, after},
		{"the backup does not hold it after all", loggedChange{bears: day, made: 2 * time.Second}, true, false,
			append([]loggedChange{{bears: day, made: 2 * time.Second}}, after...)},
		{"made after the backup on a clock put back", loggedChange{bears: day, made: -50 * m}, true, false,
			append([]loggedChange{{bears: day, made: -50 * m}}, after...)},
		{"made after the backup", loggedChange{bears: day, made: 5 * m}, false, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.ship(t)
			lab.files.put(lab.shipped()+"binlog.000004.gz", packedLog(string(logSince(base, append([]loggedChange{tc.later}, after...)))))
			target, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, halfPastTwelve())
			if !tc.first {
				requireLostRefusal(t, err, base, tc.later.made)
				return
			}
			if err != nil {
				t.Fatalf("the first look: %v", err)
			}
			lab.savedByTheOperator(t, logSince(base, tc.saved))

			err = lab.adapter.ReplaceDatabase(context.Background(), lab.source, target)

			if !tc.replaced {
				lab.requireRefusedUntouched(t, err, base, tc.later.made)
			} else if err != nil {
				t.Fatalf("the second look: %v", err)
			}
		})
	}
}

// A time is named only when nothing else stands in its way: neither refusal sends a customer into the other.
func TestMySQLRefusalsNameOnlyTimesThatWorkForBothReasons(t *testing.T) {
	const m = time.Minute
	operator := replayPaths()[0]
	big := loggedChange{bears: 5 * m, made: 5 * m, size: 25*mib - 19}

	_, err := operator.ask(t, logSince(operator.base, []loggedChange{big, {bears: 20 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}}), at(6, 15))
	requireLostRefusal(t, err, operator.base)

	// Past the next backup its own log counts, and in place no later look is relied on.
	lab := newMySQLShipLab(t)
	lab.ship(t)
	lab.files.put(k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))+bigRunKey,
		mocoBinlogs(t, logSince(at(6, 0), []loggedChange{{bears: 370 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}})))
	lab.files.put(lab.shipped()+"binlog.000004.gz", packedLog(string(logSince(at(12, 0), []loggedChange{{bears: day, made: -10 * m}, {bears: 5 * m, made: 5 * m}}))))
	_, err = lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, domain.RestoreRequest{TargetTime: zoned(at(6, 30))})
	requireLostRefusal(t, err, at(6, 0), 10*m)

	big.bears, big.made = 12*m, 12*m
	_, err = operator.ask(t, logSince(operator.base, []loggedChange{{bears: 20 * m, made: 10 * m}, big}), at(6, 30))
	if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), "25 MB") || strings.Contains(err.Error(), "just before that change") {
		t.Fatalf("err %v", err)
	}
}

// What was measured before times were is measured once more.
func TestMySQLReplayMeasureWithoutTimesIsNotReused(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.files.put("record", []byte(`{"size":1,"large":[]}`))
	if _, kept := keptRecord(context.Background(), lab.files, "", replaySource{size: 1, record: "record"}); kept {
		t.Fatal("a record that holds no times was used")
	}
}
