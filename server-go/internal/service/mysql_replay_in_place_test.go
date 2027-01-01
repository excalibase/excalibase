package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// halfPastTwelve is a time only the shipped binlogs reach, past the 12:00 backup.
func halfPastTwelve() domain.RestoreRequest {
	return domain.RestoreRequest{TargetTime: zoned(at(12, 30))}
}

func (lab *mysqlShipLab) requireUntouched(t *testing.T) {
	t.Helper()
	for _, call := range lab.mock.Calls {
		if strings.HasPrefix(call, "Delete") {
			t.Errorf("the database was touched: %s", call)
		}
	}
}

// In place the safety backup saves the base run's binlogs, and MOCO then replays the whole file: a large change
// from before the dump counts, and is refused before writes close.
func TestMySQLInPlaceRefusesWhatMOCOWillReplayAfterTheSafetyBackup(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.ship(t)
	lab.files.put(lab.shipped()+"binlog.000004.gz", packedLog(string(binlogWithChange(at(11, 0), 40*mib))))

	_, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, halfPastTwelve())

	if !errors.Is(err, ErrRestoreTargetInvalid) {
		t.Fatalf("err %v", err)
	}
}

// The safety backup changes what is replayed, so it is judged again before the database is removed.
func TestMySQLInPlaceJudgesAgainBeforeRemovingTheDatabase(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.ship(t)
	target, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, halfPastTwelve())
	if err != nil {
		t.Fatal(err)
	}
	prefix := k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))
	lab.files.put(prefix+"20261011-120000/"+k8s.MOCOBinlogFile, mocoBinlogs(t, binlogWithChange(at(11, 0), 40*mib)))
	lab.files.put(prefix+"20261011-133000/dump.tar", []byte("safety"))
	lab.files.keys = append(lab.files.keys, prefix+"20261011-120000/"+k8s.MOCOBinlogFile, prefix+"20261011-133000/dump.tar")

	err = lab.adapter.ReplaceDatabase(context.Background(), lab.source, target)

	if !errors.Is(err, ErrDatabaseNotReplaced) || !errors.Is(err, ErrRestoreTargetInvalid) {
		t.Fatalf("err %v", err)
	}
	lab.requireUntouched(t)
}
