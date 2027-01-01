package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// requireUnsureWords has err refuse asked because no backup serves it, and returns the times it names.
func requireUnsureWords(t *testing.T, err error, asked time.Time) []string {
	t.Helper()
	if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), asked.Format(time.RFC3339)+" cannot be restored exactly: a backup may have been running. Choose ") {
		t.Fatalf("%s: err %v", asked, err)
	}
	var refusal *RestoreTargetError
	if !errors.As(err, &refusal) || len(refusal.Message) > 200 {
		t.Errorf("the reason is missing or cut: %v", err)
	}
	return namedTime.FindAllString(err.Error(), -1)[1:]
}

// requireUnsure asks the path for when, which is refused with nothing touched, and then for each time named.
func (p replayPath) requireUnsure(t *testing.T, log []byte, when time.Time) {
	t.Helper()
	touched, err := p.ask(t, log, when)
	if touched {
		t.Fatal("something was touched")
	}
	for _, named := range requireUnsureWords(t, err, when) {
		offered, _ := time.Parse(time.RFC3339, named)
		if _, err := p.ask(t, log, offered); err != nil {
			t.Errorf("the named time %s: %v", named, err)
		}
	}
}

// Whatever way a restore starts, a time the customer asks for is restored only from a backup that serves it.
func TestMySQLAskedTimeIsServedByItsBackup(t *testing.T) {
	const m, s = time.Minute, time.Second
	for _, way := range replayPaths(backupsStored(3 * m)) {
		t.Run(way.name, func(t *testing.T) {
			log := logSince(way.base, []loggedChange{{bears: m, made: m}, {bears: 10 * m, made: 10 * m}})
			for _, near := range []time.Duration{s, m, 3 * m, 3*m + storeClockSlack} {
				way.requireUnsure(t, log, way.base.Add(near))
			}
			for _, after := range []time.Duration{0, 3*m + storeClockSlack + s, 20 * m} {
				if _, err := way.ask(t, log, way.base.Add(after)); err != nil {
					t.Errorf("%s after the backup began: %v", after, err)
				}
			}
		})
	}
}

// requireAnswer asks the backups for a time: with no times named it is accepted, otherwise the refusal names them.
func requireAnswer(t *testing.T, backups []mysqlBackup, asked time.Time, named []string) {
	t.Helper()
	_, err := resolveMySQLRestorePoint(backups, nil, toTimeOf(asked))
	if named == nil {
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	if got := requireUnsureWords(t, err, asked.Truncate(time.Second)); !slices.Equal(got, named) {
		t.Errorf("%q names %v, want %v", err, got, named)
	}
}

// The cases of a cluster: its operator always takes the newest backup begun by then.
func TestMySQLClusterTimesAroundABackup(t *testing.T) {
	const m, s = time.Minute, time.Second
	six := at(6, 0)
	for name, tc := range map[string]struct {
		dated func(string) time.Time
		asked time.Time
		named []string
	}{
		"just before it":              {backupsStored(m), six.Add(-s), nil},
		"exactly it":                  {backupsStored(m), six, nil},
		"the same second":             {backupsStored(m), six.Add(900 * time.Millisecond), nil},
		"while it ran":                {backupsStored(m), six.Add(30 * s), []string{"2026-10-11T05:59:59Z", "2026-10-11T06:00:00Z", "2026-10-11T06:01:06Z"}},
		"well after it":               {backupsStored(m), six.Add(m + storeClockSlack + s), nil},
		"stored in parts of a second": {backupsStored(m + 700*time.Millisecond), six.Add(m + storeClockSlack), []string{"2026-10-11T05:59:59Z", "2026-10-11T06:00:00Z", "2026-10-11T06:01:06Z"}},
		"a long dump":                 {backupsStored(4 * time.Hour), at(6, 10), []string{"2026-10-11T05:59:59Z", "2026-10-11T06:00:00Z", "2026-10-11T06:15:00Z"}},
		"stored after the next began": {backupsStored(7 * time.Hour), at(6, 10), []string{"2026-10-11T05:59:59Z", "2026-10-11T06:00:00Z", "2026-10-11T06:15:00Z"}},
		"the store slightly behind":   {backupsStored(-2 * s), six.Add(30 * s), nil},
		"the store far behind":        {backupsStored(-m), at(6, 10), []string{"2026-10-11T05:59:59Z", "2026-10-11T06:00:00Z", "2026-10-11T06:15:00Z"}},
		"no dates":                    {undated, at(6, 10), []string{"2026-10-11T05:59:59Z", "2026-10-11T06:00:00Z", "2026-10-11T06:15:00Z"}},
	} {
		t.Run(name, func(t *testing.T) {
			objects := []StoredObject{}
			for _, key := range catalogKeys() {
				objects = append(objects, StoredObject{Key: key, Written: tc.dated(key)})
			}
			backups := readMySQLBackupObjects(objects, catalogPrefix)
			requireAnswer(t, backups, tc.asked, tc.named)
			if point, err := resolveMySQLRestorePoint(backups, nil, domain.RestoreRequest{BackupID: "20261011-060000"}); err != nil || !point.Equal(six) {
				t.Errorf("the backup by name: %v %v", point, err)
			}
			if point, err := resolveMySQLRestorePoint(backups, nil, domain.RestoreRequest{}); err != nil || !point.Equal(at(12, 0)) {
				t.Errorf("the newest: %v %v", point, err)
			}
		})
	}
}

// A single host serves a time near a backup from an earlier one of the same server.
func TestHostMySQLTimeIsServedFromAnEarlierBackup(t *testing.T) {
	const m = time.Minute
	run := func(id, server string, later time.Duration) S3Object {
		key := hostRuns + id + "-" + server + "/" + hostMySQLManifestFile
		return S3Object{Key: key, LastModified: runOfKey(key).Add(later)}
	}
	shipped := map[string]hostMySQLShipMark{serverA: {Server: serverA, Through: at(13, 0), NextBinlog: "binlog.000009"}}
	for name, tc := range map[string]struct {
		runs        []S3Object
		marks       map[string]hostMySQLShipMark
		asked       time.Time
		base, cover string
	}{
		"covered by the next backup": {[]S3Object{run("20261011-000000", serverA, m), run("20261011-060000", serverA, 10*m), run("20261011-120000", serverA, m)}, nil, at(6, 5),
			"20261011-000000", "20261011-120000"},
		"covered by what was shipped": {[]S3Object{run("20261011-000000", serverA, m), run("20261011-060000", serverA, 10*m)}, shipped, at(6, 5),
			"20261011-000000", "20261011-000000"},
		"two backups close together": {[]S3Object{run("20261011-000000", serverA, m), run("20261011-060000", serverA, 4*m), run("20261011-060300", serverA, 4*m), run("20261011-120000", serverA, m)}, nil, at(6, 4),
			"20261011-000000", "20261011-120000"},
		"well after it": {[]S3Object{run("20261011-000000", serverA, m), run("20261011-060000", serverA, 10*m)}, shipped, at(6, 11),
			"20261011-060000", "20261011-060000"},
		"the first backup":     {[]S3Object{run("20261011-000000", serverA, 10*m), run("20261011-060000", serverA, m)}, nil, at(0, 5), "", ""},
		"not saved far enough": {[]S3Object{run("20261011-000000", serverA, m), run("20261011-060000", serverA, 10*m), run("20261011-120000", serverB, m)}, nil, at(6, 5), "", ""},
		"another server's":     {[]S3Object{run("20261011-000000", serverA, m), run("20261011-060000", serverB, 10*m), run("20261011-120000", serverB, m)}, shipped, at(6, 5), "", ""},
	} {
		point, err := resolveHostMySQLPoint(readHostMySQLRuns(tc.runs, hostRuns), tc.marks, toTimeOf(tc.asked))
		if tc.base == "" {
			requireUnsureWords(t, err, tc.asked)
		} else if err != nil || point.Base.ID != tc.base || point.Cover.ID != tc.cover || !point.Replay || !point.Point.Equal(tc.asked) {
			t.Errorf("%s: %+v %v, want base %s, cover %s", name, point, err, tc.base, tc.cover)
		}
	}
}

// The backups may change between the two looks of a restore in place: a time is asked for again at the last one,
// the newest state is not.
func TestMySQLInPlaceAsksForTheTimeAgainBeforeTheDatabaseIsRemoved(t *testing.T) {
	for name, tc := range map[string]struct {
		req     domain.RestoreRequest
		other   time.Time
		refused bool
	}{
		"a time":           {halfPastTwelve(), at(12, 29), true},
		"the newest state": {domain.RestoreRequest{}, at(12, 50), false},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.files.dated = backupsStored(0)
			lab.ship(t)
			target, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, tc.req)
			if err != nil {
				t.Fatal(err)
			}
			lab.files.dated = backupsStored(5 * time.Hour)
			// The other backup, and the restore's own safety copy.
			lab.backupsEnded(t, tc.other, at(13, 5))
			err = lab.adapter.ReplaceDatabase(context.Background(), lab.source, target)
			deleted := slices.ContainsFunc(lab.mock.Calls, func(call string) bool { return strings.HasPrefix(call, "Delete") })
			if tc.refused {
				if !errors.Is(err, ErrDatabaseNotReplaced) || deleted || !strings.Contains(err.Error(), "a backup may have been running") {
					t.Fatalf("err %v, deleted %v", err, deleted)
				}
			} else if errors.Is(err, ErrDatabaseNotReplaced) {
				t.Fatalf("the newest state: %v", err)
			}
		})
	}
}

// backupsEnded has the bucket hold more backups, in the store's order.
func (lab *mysqlShipLab) backupsEnded(t *testing.T, began ...time.Time) {
	t.Helper()
	for _, when := range began {
		run := mysqlSourcePrefix() + when.Format(k8s.MOCOBackupTimeFormat) + "/"
		lab.files.put(run+k8s.MOCODumpFile, []byte("dump"))
		lab.files.put(run+k8s.MOCOBinlogFile, mocoBinlogs(t, logSince(when, nil)))
		lab.files.keys = append(lab.files.keys, run+k8s.MOCOBinlogFile, run+k8s.MOCODumpFile)
	}
	slices.Sort(lab.files.keys)
}

// backupRuns has the cluster show a backup that runs since then.
func (lab *mysqlAdapterLab) backupRuns(t *testing.T, since time.Time) {
	t.Helper()
	job := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "batch/v1", "kind": "Job",
		"status": map[string]interface{}{"startTime": since.Format(time.RFC3339), "active": int64(1)}}}
	job.SetName(k8s.MySQLBackupCronJobName(lab.source.Infra) + since.Format("-20060102150405"))
	job.SetNamespace(lab.source.Namespace)
	if err := lab.mock.ApplyCRD(context.Background(), k8s.JobGVR, lab.source.Namespace, job); err != nil {
		t.Fatal(err)
	}
}

// Next to a backup that still runs, a restore in place is refused with times that are accepted when they are asked
// for. What was saved reaches to 13:00, and the backup before the running ones began at 12:00.
func TestMySQLTimeBesideARunningBackup(t *testing.T) {
	for name, tc := range map[string]struct {
		began      []time.Time
		newProject bool
		stored     time.Duration
		ways       string
	}{
		"begun before":              {began: []time.Time{at(12, 29)}, ways: "2026-10-11T12:28:59Z or 2026-10-11T12:59:00Z"},
		"two of them":               {began: []time.Time{at(12, 29), at(12, 10)}, ways: "2026-10-11T12:09:59Z or 2026-10-11T12:59:00Z"},
		"nothing saved long after":  {began: []time.Time{at(12, 29), at(12, 45)}, ways: "2026-10-11T12:28:59Z, or try a later time when it has ended"},
		"close to the last backup":  {began: []time.Time{at(12, 1)}, stored: 10 * time.Minute, ways: "2026-10-11T12:00:00Z (the backup) or 2026-10-11T12:31:00Z"},
		"begun after":               {began: []time.Time{at(12, 31)}},
		"begun long before":         {began: []time.Time{at(11, 50)}},
		"a new project, own replay": {began: []time.Time{at(12, 29)}, newProject: true},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLShipLab(t)
			lab.files.dated = backupsStored(tc.stored)
			lab.ship(t)
			for _, began := range tc.began {
				lab.backupRuns(t, began)
			}
			ask := func(when time.Time) error { return lab.askBeside(t, when, tc.newProject) }
			if tc.ways == "" {
				if err := ask(at(12, 30)); err != nil {
					t.Fatal(err)
				}
				return
			}
			requireWays(t, ask, at(12, 30), "a backup had just begun and still runs. Choose "+tc.ways)
		})
	}
}

// askBeside asks for when, in place by the check and by the restore itself, which agree.
func (lab *mysqlShipLab) askBeside(t *testing.T, when time.Time, newProject bool) error {
	t.Helper()
	req := toTimeOf(when)
	if newProject {
		return lab.adapter.CheckRestoreTarget(context.Background(), lab.source, req)
	}
	_, restored := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, req)
	req.Mode = domain.RestoreModeInPlace
	err := lab.adapter.CheckRestoreTarget(context.Background(), lab.source, req)
	if (restored != nil) != (err != nil) {
		t.Errorf("%s: the check says %v, the restore %v", when, err, restored)
	}
	return err
}

// A new project the operator fills by itself minds a running backup too.
func TestMySQLNewProjectBesideARunningBackup(t *testing.T) {
	if _, err := resolveMySQLRestorePoint(datedCatalog(), nil, toTimeOf(at(6, 40)), at(6, 30)); !errors.Is(err, ErrRestoreTargetInvalid) {
		t.Errorf("err %v", err)
	}
}

// requireWays has ask refuse when for the reason said, and accept every time named there.
func requireWays(t *testing.T, ask func(time.Time) error, when time.Time, said string) {
	t.Helper()
	err := ask(when)
	want := when.Format(time.RFC3339) + " cannot be restored exactly: " + said
	if !errors.Is(err, ErrRestoreTargetInvalid) || err.Error() != want || len(want) > 200 {
		t.Fatalf("%v, want %q", err, want)
	}
	requireAccepted(t, ask, namedTime.FindAllString(err.Error(), -1)[1:])
}

func requireAccepted(t *testing.T, ask func(time.Time) error, named []string) {
	t.Helper()
	for _, one := range named {
		when, _ := time.Parse(time.RFC3339, one)
		if err := ask(when); err != nil {
			t.Errorf("the named time %s: %v", one, err)
		}
	}
}

// Changes that would be lost leave no time to offer that the running backup would refuse in its turn, whether the
// logs lie with the backup or were uploaded since.
func TestMySQLLostChangesOfferNoTimeBesideARunningBackup(t *testing.T) {
	const m, s = time.Minute, time.Second
	lost := []loggedChange{{bears: 40 * m, made: 10 * m}, {bears: 11 * m, made: 11 * m}}
	withBackup := newMySQLAdapterLab(t, sourceKeys()...)
	withBackup.files.put(mysqlSourcePrefix()+bigRunKey, mocoBinlogs(t, logSince(at(6, 0), lost)))
	uploaded := newMySQLShipLab(t)
	uploaded.ship(t)
	uploaded.files.put(uploaded.shipped()+"binlog.000004.gz", gzipped(string(logSince(at(12, 0), lost))))
	for name, tc := range map[string]struct {
		lab  *mysqlAdapterLab
		base time.Time
	}{"with the backup": {withBackup, at(6, 0)}, "uploaded since": {uploaded.mysqlAdapterLab, at(12, 0)}} {
		t.Run(name, func(t *testing.T) {
			tc.lab.restoreReady(t)
			tc.lab.sourceMemory(t, "1Gi")
			tc.lab.files.dated = backupsStored(0)
			ask := func(when time.Time) error {
				_, err := tc.lab.adapter.InPlaceRecoveryTarget(context.Background(), tc.lab.source, toTimeOf(when))
				return err
			}
			requireLostRefusal(t, ask(tc.base.Add(36*m)), tc.base, 10*m, 40*m+s)
			tc.lab.backupRuns(t, tc.base.Add(5*m))
			requireLostRefusal(t, ask(tc.base.Add(36*m)), tc.base, 40*m+s)
			if err := ask(tc.base.Add(40*m + s)); err != nil {
				t.Errorf("the named time: %v", err)
			}
		})
	}
}

// A time offered next to a finished backup is not one a running backup would have refused.
func TestMySQLTimeOfferedAfterABackupIsNotBesideARunningOne(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.files.dated = backupsStored(10 * time.Minute)
	lab.ship(t)
	lab.backupRuns(t, at(12, 7))
	req := toTimeOf(at(12, 5))
	req.Mode = domain.RestoreModeInPlace
	named := requireUnsureWords(t, lab.adapter.CheckRestoreTarget(context.Background(), lab.source, req), at(12, 5))
	if want := []string{"2026-10-11T11:59:59Z", "2026-10-11T12:00:00Z"}; !slices.Equal(named, want) {
		t.Errorf("named %v, want %v", named, want)
	}
}

// However late, early or missing a store's dates are, only the first minutes after a backup are refused, and every
// time named there is accepted.
func TestMySQLStoreDatesRefuseOnlyTheFirstMinutes(t *testing.T) {
	const limit = int(dumpStartLimit / time.Minute)
	for name, dated := range map[string]func(string) time.Time{"copied later": backupsStored(2400 * time.Hour), "no date": undated, "dated early": backupsStored(-time.Hour)} {
		objects, runs := []StoredObject{}, []S3Object{}
		for _, key := range catalogKeys() {
			objects = append(objects, StoredObject{Key: key, Written: dated(key)})
		}
		for _, id := range []string{"20261011-000000", "20261011-060000", "20261011-120000"} {
			key := hostRuns + id + "-" + serverA + "/" + hostMySQLManifestFile
			runs = append(runs, S3Object{Key: key, LastModified: dated(key)})
		}
		cluster := minutesRefused(t, func(when time.Time) error {
			_, err := resolveMySQLRestorePoint(readMySQLBackupObjects(objects, catalogPrefix), nil, toTimeOf(when))
			return err
		})
		host := minutesRefused(t, func(when time.Time) error {
			_, err := resolveHostMySQLPoint(readHostMySQLRuns(runs, hostRuns), nil, toTimeOf(when))
			return err
		})
		// A single host has an earlier backup for all but the first.
		if cluster != 2*(limit-1) || host != limit-1 {
			t.Errorf("%s: of 12 hours %d minutes refused on a cluster, %d on a single host", name, cluster, host)
		}
	}
}

// minutesRefused is how many of the 12 hours' minutes ask refuses, each with times it accepts.
func minutesRefused(t *testing.T, ask func(time.Time) error) int {
	t.Helper()
	refused := 0
	for minute := range 12*60 + 1 {
		when := at(0, 0).Add(time.Duration(minute) * time.Minute)
		if err := ask(when); err != nil {
			refused++
			requireAccepted(t, ask, requireUnsureWords(t, err, when))
		}
	}
	return refused
}
