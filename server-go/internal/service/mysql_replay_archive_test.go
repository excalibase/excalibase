package service

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// numberedLog is a log and the number in its name.
type numberedLog struct {
	number  int
	changes []loggedChange
}

// packedAsTheyLie is the operator's archive of logs, in the order given.
func packedAsTheyLie(t *testing.T, base time.Time, logs []numberedLog) []byte {
	t.Helper()
	var out bytes.Buffer
	packed, err := zstd.NewWriter(&out)
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewWriter(packed)
	for _, log := range logs {
		content := logSince(base, log.changes)
		if err := archive.WriteHeader(&tar.Header{Name: "binlog/" + binlogName(log.number), Size: int64(len(content)), Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(archive.Close(), packed.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// operatorAsks restores to wanted from the operator's archive: a new project, in place, and as the database is about to
// be removed.
func operatorAsks(t *testing.T, archive []byte, wanted time.Time) map[string]error {
	t.Helper()
	ctx, req := context.Background(), domain.RestoreRequest{TargetTime: zoned(wanted)}
	lab := func() *mysqlAdapterLab {
		lab := newMySQLAdapterLab(t, sourceKeys()...)
		lab.restoreReady(t)
		lab.sourceMemory(t, "1Gi")
		lab.files.put(k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))+bigRunKey, archive)
		return lab
	}
	made, first, second := lab(), lab(), lab()
	_, newErr := made.adapter.Restore(ctx, made.source, restoreRequest(req))
	_, firstErr := first.adapter.InPlaceRecoveryTarget(ctx, first.source, req)
	secondErr := second.adapter.ReplaceDatabase(ctx, second.source, map[string]interface{}{"restorePoint": wanted.Format(time.RFC3339)})
	return map[string]error{"new project": newErr, "in place": firstErr, "before the database is removed": secondErr}
}

// archiveCase is an archive of logs and what a restore to wanted from it answers.
type archiveCase struct {
	logs   []numberedLog
	wanted time.Duration
	named  []time.Duration
	lost   bool
}

// requireJudged asks for tc's time on every way the archive is replayed, and for each time a refusal names.
func requireJudged(t *testing.T, base time.Time, tc archiveCase) {
	t.Helper()
	archive := packedAsTheyLie(t, base, tc.logs)
	for path, err := range operatorAsks(t, archive, base.Add(tc.wanted)) {
		if tc.lost {
			requireNamedTimesWork(t, archive, path, requireLostRefusal(t, err, base, tc.named...))
		} else if err != nil {
			t.Errorf("%s: an honest restore: %v", path, err)
		}
	}
}

func requireNamedTimesWork(t *testing.T, archive []byte, path string, named []time.Time) {
	t.Helper()
	for _, when := range named {
		if err := operatorAsks(t, archive, when)[path]; err != nil {
			t.Errorf("%s: the named time %s: %v", path, when, err)
		}
	}
}

// A directory packed by tar has its files in any order; the replay takes them by number.
func TestMySQLArchiveIsJudgedInTheOrderOfItsLogsNumbers(t *testing.T) {
	const m = time.Minute
	base := at(6, 0)
	// minute is an honest log of the i-th minute, closed at its end.
	minute := func(number, i int) numberedLog {
		from := time.Duration(i) * m
		return numberedLog{number, []loggedChange{{bears: from, made: from}, {bears: from + 30*time.Second, made: from + 30*time.Second}, {bears: from + 59*time.Second, kind: kindRotate}}}
	}
	mixed := []numberedLog{}
	for _, number := range []int{11, 5, 10, 12, 8, 6, 4, 1, 7, 9, 13, 2, 3} {
		mixed = append(mixed, minute(number, number))
	}
	missing := slices.DeleteFunc(slices.Clone(mixed), func(log numberedLog) bool { return log.number == 6 })
	for name, tc := range map[string]archiveCase{
		"honest, in any order":                        {logs: mixed, wanted: 12 * m},
		"honest, backwards":                           {logs: []numberedLog{minute(3, 3), minute(2, 2), minute(1, 1)}, wanted: 3 * m},
		"honest, a number missing":                    {logs: missing, wanted: 12 * m},
		"honest, numbers grow by a digit":             {logs: []numberedLog{minute(1_000_000, 2), minute(999_999, 1), minute(1_000_001, 3)}, wanted: 3 * m},
		"honest, from nine to ten":                    {logs: []numberedLog{minute(10, 2), minute(9, 1), minute(11, 3)}, wanted: 3 * m},
		"a later time in one of many":                 {logs: append([]numberedLog{{14, []loggedChange{{bears: 20 * m, made: 14 * m}, {bears: 15 * m, made: 15 * m}}}}, mixed...), wanted: 17 * m, named: []time.Duration{14 * m, 20*m + time.Second}, lost: true},
		"a later time, the change after it before it": {logs: []numberedLog{{2, []loggedChange{{bears: 11 * m, made: 11 * m}}}, {1, []loggedChange{{bears: 20 * m, made: 10 * m}}}}, wanted: 15 * m, named: []time.Duration{10 * m, 20*m + time.Second}, lost: true},
		"a clock put back between two":                {logs: []numberedLog{{2, []loggedChange{{bears: 10 * m, made: 10 * m}}}, {1, []loggedChange{{bears: 25 * m, made: 25 * m}}}}, wanted: 20 * m, named: []time.Duration{10 * m, 25*m + time.Second}, lost: true},
		"the same, numbers grow by a digit":           {logs: []numberedLog{{1_000_000, []loggedChange{{bears: 10 * m, made: 10 * m}}}, {999_999, []loggedChange{{bears: 25 * m, made: 25 * m}}}}, wanted: 20 * m, named: []time.Duration{10 * m, 25*m + time.Second}, lost: true},
	} {
		t.Run(name, func(t *testing.T) { requireJudged(t, base, tc) })
	}
}

// A copy that runs a moment behind hides a second at the end of each of its logs. However many logs there are, only
// those seconds are refused.
func TestMySQLArchiveOfManyLogsRefusesOnlyTheSecondsItHides(t *testing.T) {
	const s = time.Second
	base, logs := at(6, 0), []numberedLog{}
	for i := range 1100 {
		start := time.Duration(i) * 10 * s
		logs = append(logs, numberedLog{i + 1, []loggedChange{{bears: start, made: start}, {bears: start + 11*s, kind: kindRotate}}})
	}
	archive := packedAsTheyLie(t, base, logs)
	for _, log := range []time.Duration{500, 1050} {
		start := log * 10 * s
		for path, err := range operatorAsks(t, archive, base.Add(start+5*s)) {
			if err != nil {
				t.Errorf("%s: an honest restore after log %d: %v", path, log, err)
			}
		}
		for _, err := range operatorAsks(t, archive, base.Add(start+s)) {
			requireLostRefusal(t, err, base, start, start+2*s)
		}
	}
}

// Two logs of one number have no order: nothing is guessed.
func TestMySQLArchiveWithALogTwiceIsNotJudged(t *testing.T) {
	log := numberedLog{1, []loggedChange{{bears: time.Minute, made: time.Minute}}}
	for path, err := range operatorAsks(t, packedAsTheyLie(t, at(6, 0), []numberedLog{log, log}), at(7, 30)) {
		if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), "could not be checked") {
			t.Errorf("%s: err %v", path, err)
		}
	}
}

// The files the platform shipped are named one by one, by number, also where the number grows by a digit.
func TestMySQLShippedLogsAreTakenByNumber(t *testing.T) {
	shipped := map[string]StoredObject{}
	for number := 999_998; number <= 1_000_001; number++ {
		shipped[binlogName(number)] = StoredObject{Key: fmt.Sprintf("run/%s.gz", binlogName(number)), Size: 1}
	}
	run := mysqlBackup{ID: "run", At: at(6, 0), Dump: true, Shipped: shipped}
	marks := map[string]mysqlShipMark{"run": {Run: "run", FirstBinlog: "binlog.999999", NextBinlog: "binlog.1000001", Through: at(7, 0)}}

	replay, err := mysqlReplayOf(&domain.DatabaseInstance{}, []mysqlBackup{run}, marks, at(6, 30))

	if err != nil || len(replay.sources) != 2 || replay.sources[0].key != "run/binlog.999999.gz" || replay.sources[1].key != "run/binlog.1000000.gz" {
		t.Fatalf("sources %+v, %v", replay.sources, err)
	}
}
