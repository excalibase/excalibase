package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	heldTestContainer = "prj-held1"
	heldTestDatabase  = "db-held1"
	heldTestBucket    = "platform-backups"
	heldTestDump      = "PGDMP custom dump bytes"
)

type heldRecord struct {
	start  storage.HeldServiceBackupStart
	status string
	size   int64
	reason string
}

type fakeHeldRecords struct {
	records   map[string]*heldRecord
	completed bool
	beginErr  error
	// failBeginFor is a service id whose record cannot be written.
	failBeginFor string
}

func newFakeHeldRecords() *fakeHeldRecords {
	return &fakeHeldRecords{records: map[string]*heldRecord{}}
}

func (f *fakeHeldRecords) SettleHeldServiceBackups(_ context.Context, _, _ string) (bool, error) {
	return f.completed, nil
}

func (f *fakeHeldRecords) BeginHeldServiceBackup(_ context.Context, start storage.HeldServiceBackupStart) error {
	if f.beginErr != nil {
		return f.beginErr
	}
	if f.failBeginFor != "" && start.ServiceID == f.failBeginFor {
		return errors.New("platform db down")
	}
	f.records[start.ID] = &heldRecord{start: start, status: "RUNNING"}
	return nil
}

func (f *fakeHeldRecords) FinishHeldServiceBackup(_ context.Context, id string, size int64) error {
	f.records[id].status, f.records[id].size = "COMPLETED", size
	return nil
}

func (f *fakeHeldRecords) FailHeldServiceBackup(_ context.Context, id, reason string) error {
	f.records[id].status, f.records[id].reason = "FAILED", reason
	return nil
}

func (f *fakeHeldRecords) only(t *testing.T) *heldRecord {
	t.Helper()
	if len(f.records) != 1 {
		t.Fatalf("want one held backup record, got %d", len(f.records))
	}
	for _, record := range f.records {
		return record
	}
	return nil
}

type fakeHomes struct{ container string }

func (f fakeHomes) ProjectForDatabase(_ context.Context, _ string) (*domain.Project, error) {
	if f.container == "" {
		return nil, storage.ErrContainerNotFound
	}
	return &domain.Project{ID: f.container}, nil
}

// fakeDumpStreamer plays the dump command and the transport: the shell prints its completion mark only after
// pg_dump exits 0, cut bytes of the stream are lost on the way, and err is what the transport reports.
type fakeDumpStreamer struct {
	out      string
	err      error
	exitCode int
	cut      int
	// swallowWriteErrors is client-go's SPDY stdout copy: a dst write error is logged and the rest discarded.
	swallowWriteErrors bool
	commands           [][]string
	inst               *domain.DatabaseInstance
}

func (f *fakeDumpStreamer) StreamDump(_ context.Context, inst *domain.DatabaseInstance, cmd []string, dst io.Writer) error {
	f.commands = append(f.commands, cmd)
	f.inst = inst
	stream := f.out
	if f.exitCode == 0 {
		stream += heldShellMark(cmd)
	}
	stream = stream[:max(len(stream)-f.cut, 0)]
	if _, err := io.Copy(dst, iotest.OneByteReader(strings.NewReader(stream))); err != nil && !f.swallowWriteErrors {
		return err
	}
	return f.err
}

var heldMarkInScript = regexp.MustCompile(`mark=([0-9a-zA-Z]+); `)

// heldShellMark is what `sh -c <script>` (or bash), which carries its mark inside the script, prints after a dump that exits 0.
func heldShellMark(cmd []string) string {
	if len(cmd) != 3 || (cmd[0] != "sh" && cmd[0] != "bash") || cmd[1] != "-c" {
		return ""
	}
	found := heldMarkInScript.FindStringSubmatch(cmd[2])
	if found == nil {
		return ""
	}
	return found[1]
}

// fakeUploader stores the object only when its body reads to EOF, the way an upload aborts on a body error.
type fakeUploader struct {
	bucket, key string
	body        []byte
	failAfter   int
	// failAtEnd reads the whole body and then refuses the object, as a store that fails its final commit.
	failAtEnd error
}

func (f *fakeUploader) Upload(_ context.Context, bucket, key string, body io.Reader) (int64, error) {
	if f.failAfter > 0 {
		_, _ = io.CopyN(io.Discard, body, int64(f.failAfter))
		return 0, errors.New("bucket went away")
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return 0, err
	}
	if f.failAtEnd != nil {
		return 0, f.failAtEnd
	}
	f.bucket, f.key, f.body = bucket, key, data
	return int64(len(data)), nil
}

type heldFixture struct {
	writer   *HeldBackupWriter
	records  *fakeHeldRecords
	k8s      *fakeDumpStreamer
	docker   *fakeDumpStreamer
	uploader *fakeUploader
}

func newHeldFixture(t *testing.T, on bool) *heldFixture {
	t.Helper()
	f := &heldFixture{records: newFakeHeldRecords(), k8s: &fakeDumpStreamer{out: heldTestDump}, docker: &fakeDumpStreamer{out: heldTestDump},
		uploader: &fakeUploader{}}
	creds := &domain.S3Credentials{Bucket: heldTestBucket, AccessKeyID: "k", SecretAccessKey: "s"}
	open := func(context.Context, *domain.S3Credentials) (ObjectUploader, error) { return f.uploader, nil }
	flags := features.NewStatic()
	if on {
		flags = features.NewStatic(features.HeldBackupWriter)
	}
	f.writer = NewHeldBackupWriter(f.records, fakeHomes{container: heldTestContainer}, StaticBackupStorage(creds), open, flags)
	f.writer.SetDumpStreamer(domain.ModeK8s, f.k8s)
	f.writer.SetDumpStreamer(domain.ModeDocker, f.docker)
	return f
}

func heldTestInstance(mode domain.DeploymentMode) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: heldTestDatabase, OrgID: "org-1", DBType: domain.PostgreSQL, DeploymentMode: mode,
		Namespace: "org-1-" + heldTestDatabase, DatabaseName: "appdb"}
}

func TestAHeldBackupDumpsThePostgresDatabaseIntoOneObjectUnderItsContainer(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	record := f.records.only(t)
	wantKey := "database/" + heldTestContainer + "/" + heldTestDatabase + "/" + record.start.ID + ".dump"
	if f.uploader.bucket != heldTestBucket || f.uploader.key != wantKey || string(f.uploader.body) != heldTestDump {
		t.Fatalf("uploaded %s/%s %q, want %s/%s", f.uploader.bucket, f.uploader.key, f.uploader.body, heldTestBucket, wantKey)
	}
	if record.status != "COMPLETED" || record.size != int64(len(heldTestDump)) {
		t.Fatalf("the record completes with the object's size: %+v", record)
	}
	start := record.start
	if start.ContainerID != heldTestContainer || start.ServiceID != heldTestDatabase || start.Kind != HeldBackupKindDatabase ||
		start.Type != HeldBackupTypePgDump || start.Location != "s3://"+heldTestBucket+"/"+wantKey {
		t.Fatalf("the record names the object: %+v", start)
	}
	command := strings.Join(f.k8s.commands[0], " ")
	if !strings.Contains(command, "pg_dump") || !strings.Contains(command, "--format=custom") || !strings.Contains(command, "-d appdb") {
		t.Fatalf("a custom-format dump of the database: %s", command)
	}
	if strings.Contains(command, "--exclude") {
		t.Fatalf("a held backup restores the whole database, end users included: %s", command)
	}
}

func TestAHeldBackupOnASingleHostUsesTheContainerStreamer(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeDocker)); err != nil {
		t.Fatal(err)
	}
	if len(f.docker.commands) != 1 || len(f.k8s.commands) != 0 || f.records.only(t).status != "COMPLETED" {
		t.Fatalf("docker dumps %d, k8s dumps %d", len(f.docker.commands), len(f.k8s.commands))
	}
}

func TestNoHeldBackupIsTakenWithTheFlagOff(t *testing.T) {
	f := newHeldFixture(t, false)
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(f.records.records) != 0 || len(f.k8s.commands) != 0 || f.uploader.key != "" {
		t.Fatal("with the flag off nothing is dumped, uploaded or recorded")
	}
}

func TestADatabaseOutsideAnyContainerGetsNoHeldBackup(t *testing.T) {
	f := newHeldFixture(t, true)
	f.writer.homes = fakeHomes{}
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(f.records.records) != 0 || len(f.k8s.commands) != 0 {
		t.Fatal("nothing is held for a database no container holds")
	}
}

func TestACompletedHeldBackupIsNotTakenAgain(t *testing.T) {
	f := newHeldFixture(t, true)
	f.records.completed = true
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(f.records.records) != 0 || len(f.k8s.commands) != 0 {
		t.Fatal("a retried removal does not dump the database twice")
	}
}

// The database is going whatever happens: a dump that fails is recorded and the removal carries on.
func TestAFailedDumpIsRecordedAndTheRemovalGoesOn(t *testing.T) {
	f := newHeldFixture(t, true)
	f.k8s.err = errors.New("pod not found")
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatalf("a failed dump never stops the removal: %v", err)
	}
	record := f.records.only(t)
	if record.status != "FAILED" || !strings.Contains(record.reason, "pod not found") {
		t.Fatalf("the failure is on the record: %+v", record)
	}
}

func TestADumpOverTheSizeCapFails(t *testing.T) {
	f := newHeldFixture(t, true)
	f.writer.SetMaxBytes(int64(len(heldTestDump)) - 1)
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	record := f.records.only(t)
	if record.status != "FAILED" || !strings.Contains(record.reason, "size cap") {
		t.Fatalf("an oversized dump fails on the cap: %+v", record)
	}
}

func TestADumpAtTheSizeCapCompletes(t *testing.T) {
	f := newHeldFixture(t, true)
	f.writer.SetMaxBytes(int64(len(heldTestDump)))
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if record := f.records.only(t); record.status != "COMPLETED" {
		t.Fatalf("a dump of exactly the cap is kept: %+v", record)
	}
}

// Without a record nothing would ever purge the object, so a record that cannot be written stops the step.
func TestARecordThatCannotBeWrittenStopsTheStep(t *testing.T) {
	f := newHeldFixture(t, true)
	f.records.beginErr = errors.New("platform db down")
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err == nil {
		t.Fatal("want the store failure back")
	}
	if len(f.k8s.commands) != 0 {
		t.Fatal("nothing is dumped without a record")
	}
}

func TestADatabaseThatLeftItsContainerMeanwhileGetsNoHeldBackup(t *testing.T) {
	f := newHeldFixture(t, true)
	f.records.beginErr = storage.ErrHeldBackupServiceGone
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatalf("a database no longer in the container is skipped: %v", err)
	}
	if len(f.k8s.commands) != 0 {
		t.Fatal("nothing is dumped")
	}
}

func TestNoBackupStoreMeansNoHeldBackup(t *testing.T) {
	f := newHeldFixture(t, true)
	f.writer.storage = StaticBackupStorage(nil)
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(f.records.records) != 0 || len(f.k8s.commands) != 0 {
		t.Fatal("nothing is recorded where nothing can be stored")
	}
}

func TestTheHeldBackupStepRunsBeforeTheDatabaseGoesAndOnlyWhenBackupsAreKept(t *testing.T) {
	svc, _, _ := setupDeletionTest(t)
	svc.SetHeldBackupWriter(newHeldFixture(t, true).writer)
	names := func(deleteBackups bool) []string {
		var out []string
		for _, step := range svc.deletionSteps(deleteBackups) {
			out = append(out, step.name)
		}
		return out
	}
	kept := strings.Join(names(false), ",")
	held := strings.Index(kept, domain.DeletionStepWriteHeldBackup)
	resources := strings.Index(kept, domain.DeletionStepDeleteResources)
	if held < 0 || held > resources {
		t.Fatalf("the held backup is taken while the database stands: %s", kept)
	}
	if strings.Contains(strings.Join(names(true), ","), domain.DeletionStepWriteHeldBackup) {
		t.Fatal("a delete that drops the backups takes no held backup")
	}
}

func TestADeleteThatKeepsBackupsUploadsTheHeldDump(t *testing.T) {
	svc, store, _ := setupDeletionTest(t)
	inst, err := store.FindByProjectID(testDeletingProj)
	if err != nil {
		t.Fatal(err)
	}
	inst.DatabaseName = "appdb"
	if err := store.Update(inst); err != nil {
		t.Fatal(err)
	}
	f := newHeldFixture(t, true)
	svc.SetHeldBackupWriter(f.writer)
	if err := svc.Deprovision(context.Background(), testDeletingProj); err != nil {
		t.Fatalf("Deprovision: %v", err)
	}
	if record := f.records.only(t); record.status != "COMPLETED" || !bytes.Equal(f.uploader.body, []byte(heldTestDump)) {
		t.Fatalf("the removal took a held backup: %+v", record)
	}
}

// failedWithNoObject says the held backup is recorded FAILED with the reason and no object was stored.
func (f *heldFixture) failedWithNoObject(t *testing.T, reason string) {
	t.Helper()
	record := f.records.only(t)
	if record.status != "FAILED" || !strings.Contains(record.reason, reason) {
		t.Fatalf("want FAILED for %q: %+v", reason, record)
	}
	if f.uploader.key != "" {
		t.Fatalf("a failed dump leaves no object: %s holds %d bytes", f.uploader.key, len(f.uploader.body))
	}
}

func (f *heldFixture) streamer(mode domain.DeploymentMode) *fakeDumpStreamer {
	if mode == domain.ModeK8s {
		return f.k8s
	}
	return f.docker
}

var heldModes = []domain.DeploymentMode{domain.ModeK8s, domain.ModeDocker}

// client-go's SPDY copy drops the cap's write error and the exec still exits 0: the cap must hold on its own.
func TestADumpOverTheSizeCapFailsWhenTheStreamDropsTheWriteError(t *testing.T) {
	for _, mode := range heldModes {
		t.Run(string(mode), func(t *testing.T) {
			f := newHeldFixture(t, true)
			f.streamer(mode).swallowWriteErrors = true
			f.writer.SetMaxBytes(int64(len(heldTestDump)) - 1)
			if err := f.writer.Write(context.Background(), heldTestInstance(mode)); err != nil {
				t.Fatal(err)
			}
			f.failedWithNoObject(t, "size cap")
		})
	}
}

func TestAnUploadThatFailsMidStreamFailsWhenTheStreamDropsTheWriteError(t *testing.T) {
	f := newHeldFixture(t, true)
	f.k8s.swallowWriteErrors = true
	f.uploader.failAfter = 4
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	f.failedWithNoObject(t, "bucket went away")
}

// A dropped exec connection reads as success in client-go: its error stream ends empty. Only the mark proves the end.
func TestAStreamCutShortIsNeverCompleted(t *testing.T) {
	for _, mode := range heldModes {
		for name, cut := range map[string]int{"last byte of the mark": 1, "whole mark": heldMarkBytes, "into the dump": heldMarkBytes + 3} {
			t.Run(string(mode)+" "+name, func(t *testing.T) {
				f := newHeldFixture(t, true)
				f.streamer(mode).cut = cut
				if err := f.writer.Write(context.Background(), heldTestInstance(mode)); err != nil {
					t.Fatal(err)
				}
				f.failedWithNoObject(t, "incomplete")
			})
		}
	}
}

func TestAPgDumpThatExitsNonZeroFails(t *testing.T) {
	for _, mode := range heldModes {
		for name, reported := range map[string]error{"exit reported": errors.New("command terminated with exit code 1"), "exit lost": nil} {
			t.Run(string(mode)+" "+name, func(t *testing.T) {
				f := newHeldFixture(t, true)
				f.streamer(mode).exitCode, f.streamer(mode).err = 1, reported
				if err := f.writer.Write(context.Background(), heldTestInstance(mode)); err != nil {
					t.Fatal(err)
				}
				f.failedWithNoObject(t, "pg_dump")
			})
		}
	}
}

// The script body is a constant: the database name and the mark enter it only as single quoted words.
func TestTheDumpCommandPassesItsValuesAsQuotedWordsWithAFreshMarkEachTime(t *testing.T) {
	f := newHeldFixture(t, true)
	inst := heldTestInstance(domain.ModeK8s)
	inst.DatabaseName = "app'; rm -rf / #"
	for range 2 {
		if err := f.writer.Write(context.Background(), inst); err != nil {
			t.Fatal(err)
		}
	}
	first, second := f.k8s.commands[0], f.k8s.commands[1]
	if strings.ReplaceAll(first[2], heldShellMark(first), "M") != strings.ReplaceAll(second[2], heldShellMark(second), "M") ||
		!strings.HasSuffix(first[2], heldDumpBody) {
		t.Fatalf("the script body never changes: %q", first[2])
	}
	if heldShellMark(first) == heldShellMark(second) || len(heldShellMark(first)) != heldMarkBytes {
		t.Fatalf("each dump has its own mark: %q %q", heldShellMark(first), heldShellMark(second))
	}
	if !slices.Contains(heldScriptWords(t, first), inst.DatabaseName) {
		t.Fatalf("the database name is one argument: %q", first)
	}
}
