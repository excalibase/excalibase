package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	mib           = 1 << 20
	bigRunKey     = "20261011-060000/binlog.tar.zst"
	backupAfterIt = "20261011-120000"
)

// binlogWithChange is a binary log holding one statement of size bytes, made at when.
func binlogWithChange(when time.Time, size int) []byte {
	event := func(kind byte, body []byte) []byte {
		out := make([]byte, 19, 19+len(body))
		binary.LittleEndian.PutUint32(out, uint32(when.Unix()))
		out[4] = kind
		binary.LittleEndian.PutUint32(out[9:], uint32(19+len(body)))
		return append(out, body...)
	}
	gtid := make([]byte, 49)
	micros := uint64(when.Add(time.Minute).Unix()) * 1_000_000
	for i := range 7 {
		gtid[42+i] = byte(micros >> (8 * i))
	}
	rows := make([]byte, size-19)
	rows[6] = 1
	return bytes.Join([][]byte{{0xfe, 'b', 'i', 'n'}, event(33, gtid), event(31, rows)}, nil)
}

// packedLog is a shipped binlog. It is only stored, not made smaller: the race detector slows packing down a lot.
func packedLog(log string) []byte {
	var out bytes.Buffer
	packed, _ := gzip.NewWriterLevel(&out, gzip.NoCompression)
	_, _ = packed.Write([]byte(log))
	_ = packed.Close()
	return out.Bytes()
}

// mocoBinlogs is a run's binlog.tar.zst holding logs. It packs for speed, not size.
func mocoBinlogs(t *testing.T, logs ...[]byte) []byte {
	t.Helper()
	var out bytes.Buffer
	packed, err := zstd.NewWriter(&out, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(128<<10))
	if err != nil {
		t.Fatal(err)
	}
	archive := tar.NewWriter(packed)
	_ = archive.WriteHeader(&tar.Header{Name: "binlog/", Typeflag: tar.TypeDir, Mode: 0o700})
	for i, log := range logs {
		_ = archive.WriteHeader(&tar.Header{Name: "binlog/" + binlogName(i+1), Size: int64(len(log)), Mode: 0o600})
		if _, err := archive.Write(log); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(archive.Close(), packed.Close()); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func emptyMOCOBinlogs(t *testing.T, keys []string) map[string][]byte {
	t.Helper()
	data := map[string][]byte{}
	empty := mocoBinlogs(t, []byte(binlogContent("binlog.000001")))
	for _, key := range keys {
		if strings.HasSuffix(key, k8s.MOCOBinlogFile) {
			data[key] = empty
		}
		// Every completed run holds its dump; this one has no events (EXC-1394).
		if strings.HasSuffix(key, k8s.MOCODumpFile) {
			data[key] = []byte{}
		}
	}
	return data
}

// put stores content at key, with the size a listing reports.
func (s *fakeShipStore) put(key string, content []byte) {
	s.data[key] = content
	if s.sizes == nil {
		s.sizes = map[string]int64{}
	}
	s.sizes[key] = int64(len(content))
}

// withChange puts a change of size bytes, made at 07:00, in the 06:00 run's binlogs.
func (lab *mysqlAdapterLab) withChange(t *testing.T, size int) {
	t.Helper()
	key := k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject)) + bigRunKey
	lab.files.put(key, mocoBinlogs(t, binlogWithChange(at(7, 0), size)))
}

func (lab *mysqlAdapterLab) sourceMemory(t *testing.T, memory string) {
	t.Helper()
	lab.liveSourceCluster(t)
	cluster := lab.mock.CRDs[sourceClusterKey]
	containers := []interface{}{map[string]interface{}{"name": "mysqld",
		"resources": map[string]interface{}{"limits": map[string]interface{}{"cpu": "1", "memory": memory}}}}
	cluster.Object["spec"].(map[string]interface{})["podTemplate"] = map[string]interface{}{
		"spec": map[string]interface{}{"containers": containers}}
}

// The limit comes from what the server has left beside its own buffer pool, 128 MiB under 2 GiB and 70% from there,
// and never exceeds what the replaying client and one packet can carry.
func TestMySQLReplayLimitGrowsWithTheMemoryLeftBesideThePool(t *testing.T) {
	for memory, want := range map[string]int64{"512Mi": 0, "1Gi": 24 * mib, "2Gi": 6710886, "4Gi": 15435038, "16Gi": 112071802, "128Gi": 500 * mib} {
		limit, err := mysqlReplayLimit(memory)
		if err != nil || limit != want {
			t.Errorf("limit at %s = %d %v, want %d", memory, limit, err, want)
		}
	}
}

// A replay the server would be killed by is refused before anything exists, naming what can be done (EXC-1289).
func TestMySQLRestoreRefusesAChangeTooLargeToReplayAndNamesTheWayOut(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.restoreReady(t)
	lab.withChange(t, 25*mib)

	_, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))}))

	if !errors.Is(err, ErrRestoreTargetInvalid) {
		t.Fatalf("err %v", err)
	}
	for _, part := range []string{"25 MB", "2026-10-11T07:00:00Z", "backup " + backupAfterIt, "nothing was changed"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("%q does not say %q", err, part)
		}
	}
	if lab.mock.Namespaces[restoredNS] {
		t.Error("a namespace was created for a refused restore")
	}
}

func TestMySQLRestoreAllowsWhatTheServerCanReplay(t *testing.T) {
	for name, tc := range map[string]struct {
		size int
		req  domain.RestoreRequest
	}{
		"a change at the limit":          {24 * mib, domain.RestoreRequest{TargetTime: zoned(at(7, 30))}},
		"the moment before the change":   {25 * mib, domain.RestoreRequest{TargetTime: zoned(at(7, 0))}},
		"exactly the backup before it":   {25 * mib, domain.RestoreRequest{BackupID: "20261011-060000"}},
		"exactly the backup that has it": {25 * mib, domain.RestoreRequest{BackupID: backupAfterIt}},
	} {
		lab := newMySQLAdapterLab(t, sourceKeys()...)
		lab.restoreReady(t)
		lab.withChange(t, tc.size)
		if _, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(tc.req)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// In place the server is the one there is, and it is refused before writes close.
func TestMySQLInPlaceRestoreRefusesByTheMemoryTheClusterHas(t *testing.T) {
	wanted := domain.RestoreRequest{TargetTime: zoned(at(7, 30))}
	for memory, fits := range map[string]bool{"1Gi": true, "4Gi": false, "16Gi": true} {
		lab := newMySQLAdapterLab(t, sourceKeys()...)
		lab.sourceMemory(t, memory)
		lab.withChange(t, 20*mib)

		_, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, wanted)

		if fits != (err == nil) || (!fits && !errors.Is(err, ErrRestoreTargetInvalid)) {
			t.Errorf("at %s: err %v", memory, err)
		}
		for _, call := range lab.mock.Calls {
			if strings.Contains(call, "Create") || strings.Contains(call, "Delete") {
				t.Errorf("at %s the check changed the cluster: %s", memory, call)
			}
		}
	}
}

// The way back to the safety copy restores exactly a backup: it reads no log and has no limit.
func TestMySQLRestoreOfExactlyABackupReadsNoBinlog(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.files.data = map[string][]byte{}

	if _, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, domain.RestoreRequest{BackupID: "20261011-060000"}); err != nil {
		t.Fatalf("an exact backup was checked against its logs: %v", err)
	}
}

// Reading the logs can take minutes, so the request that files a restore never does: the job's first step does.
func TestMySQLSubmittingARestoreReadsNoBinlog(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.restoreReady(t)
	lab.files.data = map[string][]byte{}

	err := lab.adapter.CheckRestoreTarget(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))}))

	if err != nil {
		t.Fatalf("submission read the logs: %v", err)
	}
}

// What cannot be read is not guessed to be small.
func TestMySQLRestoreRefusesAChangeLogItCannotMeasure(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.restoreReady(t)
	key := k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject)) + bigRunKey
	lab.files.data[key] = []byte("cut short")

	_, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))}))

	if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), "could not be checked") {
		t.Fatalf("err %v", err)
	}
	if lab.mock.Namespaces[restoredNS] {
		t.Error("a namespace was created for a refused restore")
	}
}

// MOCO never writes an archive without a log: one that holds none we know was not measured.
func TestMySQLRestoreRefusesAnArchiveWithNoBinlogInIt(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.restoreReady(t)
	lab.files.put(k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))+bigRunKey, mocoBinlogs(t))

	_, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))}))

	if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), "could not be checked") {
		t.Fatalf("err %v", err)
	}
}

// A measured log is not read again.
func TestMySQLReplayMeasureIsKeptBesideTheLogs(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.restoreReady(t)
	lab.withChange(t, 25*mib)
	req := restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))})
	_, first := lab.adapter.Restore(context.Background(), lab.source, req)
	key := k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject)) + bigRunKey
	whole := lab.files.data[key]
	// Same size, unreadable: only the kept measure can still answer.
	lab.files.data[key] = bytes.Repeat([]byte("x"), len(whole))

	_, second := lab.adapter.Restore(context.Background(), lab.source, req)

	if first == nil || second == nil || first.Error() != second.Error() {
		t.Fatalf("first %v, second %v", first, second)
	}
}

// A single host refuses the same way, before a container is made or removed.
func TestHostMySQLRestoreRefusesAChangeTooLargeToReplay(t *testing.T) {
	f := newHostBackupFixture(t)
	ctx := context.Background()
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
	changed := time.Date(2026, 10, 11, 10, 10, 0, 0, time.UTC)
	f.storeBinlog(t, "binlog.000006", binlogWithChange(changed, 25*mib))
	wanted := domain.RestoreRequest{NewProjectName: "copy", TargetProjectID: "copy",
		TargetTime: &domain.ZonedTime{Time: time.Date(2026, 10, 11, 10, 30, 15, 0, time.UTC)}}

	_, newErr := f.adapter.Restore(ctx, f.inst, wanted)
	_, inPlaceErr := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, wanted)

	for name, err := range map[string]error{"new project": newErr, "in place": inPlaceErr} {
		if !errors.Is(err, ErrRestoreTargetInvalid) || !strings.Contains(err.Error(), "2026-10-11T10:10:00Z") {
			t.Errorf("%s: err %v", name, err)
		}
	}
	if _, exists := f.engine.containers["excalibase-copy-mysql"]; exists {
		t.Error("a container was created for a refused restore")
	}
	before := domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: changed}}
	if _, err := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, before); err != nil {
		t.Errorf("the moment just before the change: %v", err)
	}
}

// storeBinlog replaces what the store holds of a shipped binlog.
func (f *hostBackupFixture) storeBinlog(t *testing.T, file string, content []byte) {
	t.Helper()
	packed := bytes.NewBuffer(packedLog(string(content)))
	for _, key := range f.keys("backups/p1/mysql/binlogs/") {
		if strings.HasSuffix(key, "/"+file+".gz") {
			if _, err := f.store.Upload(context.Background(), hostBucket, key, packed); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("%s was not shipped", file)
}

// Retention removes a run's records with it, and they are not taken for logs.
func TestMySQLReplayRecordsGoWithTheirRun(t *testing.T) {
	prefix := "moco/ns/name/"
	record := shippedRecordKey(prefix + mysqlShippedDir + "/20261011-060000/binlog.000001.gz")

	backups := readMySQLBackups([]string{prefix + "20261011-060000/dump.tar", record}, prefix)

	if len(backups) != 1 || len(backups[0].Keys) != 2 || len(backups[0].Shipped) != 0 || backups[0].Binlog {
		t.Fatalf("backups %+v of record %s", backups, record)
	}
}

// Shipping reads each file back anyway, so the measure is noted then and a restore need not read the file.
func TestMySQLShippingNotesTheMeasureOfEachFile(t *testing.T) {
	lab := newMySQLShipLab(t)
	lab.ship(t)

	key := lab.shipped() + "binlog.000004.gz"
	record, kept := keptRecord(context.Background(), lab.store, "", replaySource{key: key,
		size: int64(len(lab.files.data[key])), record: shippedRecordKey(key)})

	if !kept || len(record.Large) != 0 {
		t.Fatalf("record %+v kept %v of %v", record, kept, lab.files.data[shippedRecordKey(key)])
	}
}

// A file that cannot be measured is still shipped: the restore that needs it says so.
func TestMySQLShippingDoesNotFailOnAFileItCannotMeasure(t *testing.T) {
	store := &fakeShipStore{fakeObjectDeleter: newFakeObjectDeleter(), data: map[string][]byte{}}
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	content := strings.Repeat("not a binlog ", 1000)
	_, _ = writer.Write([]byte(content))
	_ = writer.Close()
	store.put("run/binlog.000001.gz", packed.Bytes())

	size, err := storedSize(context.Background(), store, "", "run/binlog.000001.gz")

	if err != nil || size != int64(len(content)) {
		t.Fatalf("size %d, %v", size, err)
	}
	if _, noted := store.data[shippedRecordKey("run/binlog.000001.gz")]; noted {
		t.Error("a measure was noted for a file that was not measured")
	}
}

// A shipped file sent again is measured again: the record is of one object.
func TestMySQLReplayMeasureOfAReplacedFileIsNotReused(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	record := replaySource{size: 1, record: "record"}
	lab.files.put("record", []byte(`{"version":1,"size":1,"large":[]}`))
	if _, kept := keptRecord(context.Background(), lab.files, "", record); !kept {
		t.Fatal("the record of this object was not used")
	}
	record.size = 2

	_, kept := keptRecord(context.Background(), lab.files, "", record)

	if kept {
		t.Fatal("the record of another object was used")
	}
}

// The shipped replay leaves out what the dump holds, so a large change from before the backup does
// not count; MOCO's own replay sends it all the same.
func TestMySQLReplayIgnoresWhatTheBaseBackupHoldsOnlyWhereItIsNotSent(t *testing.T) {
	for name, tc := range map[string]struct {
		made time.Time
		fits bool
	}{"before the backup": {at(11, 0), true}, "after the backup": {at(12, 10), false}} {
		lab := newMySQLShipLab(t)
		lab.restoreReady(t)
		lab.ship(t)
		lab.files.put(lab.shipped()+"binlog.000004.gz", packedLog(string(binlogWithChange(tc.made, 25*mib))))

		_, err := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(12, 30))}))

		if tc.fits != (err == nil) {
			t.Errorf("%s: err %v", name, err)
		}
	}
}

func TestMySQLReplayScriptsLeaveOutWhatTheServerHasExecuted(t *testing.T) {
	cluster := mysqlReplayScript(&mysqlTail{stopAt: at(12, 30), files: []StoredObject{{Key: "a/binlog.000004.gz"}}})
	host := hostMySQLLoadScript(hostMySQLLoad{stopAt: "2026-10-11 12:30:00", binlogs: []S3Object{{Key: "a/binlog.000004.gz"}}})
	for name, script := range map[string]string{"cluster": cluster, "single host": host} {
		if !strings.Contains(script, "@@GLOBAL.gtid_executed") || !strings.Contains(script, `mysqlbinlog --exclude-gtids="$executed"`) {
			t.Errorf("%s replay sends what the dump holds:\n%s", name, script)
		}
	}
}

// A restore runs as a job: the refusal and the way out it names must be what the job tells the customer.
func TestARestoreJobTellsTheCustomerTheRefusal(t *testing.T) {
	lab := newMySQLAdapterLab(t, sourceKeys()...)
	lab.restoreReady(t)
	lab.withChange(t, 25*mib)
	_, refused := lab.adapter.Restore(context.Background(), lab.source, restoreRequest(domain.RestoreRequest{TargetTime: zoned(at(7, 30))}))
	lab.sourceMemory(t, "1Gi")
	_, inPlace := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, domain.RestoreRequest{TargetTime: zoned(at(7, 30))})

	for name, err := range map[string]error{"new project": refused, "in place": inPlace} {
		reason := publicRestoreFailure(fmt.Errorf("restore %s: %w", mysqlSourceProject, err))
		if !strings.Contains(reason, "backup "+backupAfterIt) || !strings.Contains(reason, "nothing was changed") {
			t.Errorf("%s: the job says %q", name, reason)
		}
	}
}

// A single host's records go with the shipped binlogs they are of.
func TestHostMySQLRetentionDeletesTheRecordsOfTheBinlogsItDeletes(t *testing.T) {
	f := newHostBackupFixture(t)
	ctx := context.Background()
	for range 3 {
		if _, err := f.adapter.RunScheduled(ctx, f.inst); err != nil {
			t.Fatal(err)
		}
		f.tick(4 * 24 * time.Hour)
	}
	records := "backups/p1/mysql/" + replayRecordDir + "/" + serverA + "/"
	old, kept := records+"binlog.000003.gz"+replayRecordSuffix, records+"binlog.000099.gz"+replayRecordSuffix
	for _, key := range []string{old, kept} {
		if _, err := f.store.Upload(ctx, hostBucket, key, strings.NewReader("{}")); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := f.adapter.PurgeExpired(ctx, f.inst); err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}

	left := f.keys(records)
	if len(left) != 1 || !strings.HasSuffix(left[0], "binlog.000099.gz"+replayRecordSuffix) {
		t.Fatalf("records left: %v", left)
	}
}
