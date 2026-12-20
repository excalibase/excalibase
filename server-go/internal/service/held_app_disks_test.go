package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	utilexec "k8s.io/client-go/util/exec"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const heldTestApp = "app-held1"

// diskTar is a tar of a disk with two files, as a tool container or a pod prints it.
func diskTar(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := tar.NewWriter(&buf)
	for _, name := range []string{"./", "./data.db", "./sub/note.txt"} {
		if name == "./" {
			if err := writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		body, ok := files[name]
		if !ok {
			continue
		}
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Uid: 1000}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

var heldTestFiles = map[string]string{"./data.db": strings.Repeat("rows ", 500), "./sub/note.txt": "hello"}

type fakeDiskStreamer struct {
	out       []byte
	err       error
	cut       int
	exists    bool
	existsErr error
	asked     []string
	streamed  int
}

func (f *fakeDiskStreamer) AppDiskExists(_ context.Context, namespace, appID string, _ apphost.AppDisk) (bool, error) {
	f.asked = append(f.asked, namespace+"/"+appID)
	return f.exists, f.existsErr
}

func (f *fakeDiskStreamer) StreamAppDisk(_ context.Context, _, _ string, _ apphost.AppDisk, dst io.Writer) error {
	f.streamed++
	stream := f.out[:max(len(f.out)-f.cut, 0)]
	if _, err := io.Copy(dst, iotest.OneByteReader(bytes.NewReader(stream))); err != nil {
		return err
	}
	return f.err
}

type fakeApps struct {
	apps []*apphost.App
	err  error
}

func (f fakeApps) List(string) ([]*apphost.App, error) { return f.apps, f.err }

type appDiskFixture struct {
	writer   *HeldAppDiskWriter
	records  *fakeHeldRecords
	k8s      *fakeDiskStreamer
	docker   *fakeDiskStreamer
	uploader *fakeUploader
	apps     *fakeApps
}

func newAppDiskFixture(t *testing.T, on bool, apps ...*apphost.App) *appDiskFixture {
	t.Helper()
	tarball := diskTar(t, heldTestFiles)
	f := &appDiskFixture{records: newFakeHeldRecords(), k8s: &fakeDiskStreamer{out: tarball, exists: true},
		docker: &fakeDiskStreamer{out: tarball, exists: true}, uploader: &fakeUploader{}, apps: &fakeApps{apps: apps}}
	creds := &domain.S3Credentials{Bucket: heldTestBucket, AccessKeyID: "k", SecretAccessKey: "s"}
	open := func(context.Context, *domain.S3Credentials) (ObjectUploader, error) { return f.uploader, nil }
	flags := features.NewStatic()
	if on {
		flags = features.NewStatic()
	}
	f.writer = NewHeldAppDiskWriter(f.records, fakeHomes{container: heldTestContainer}, f.apps, StaticBackupStorage(creds), open, flags)
	f.writer.SetStreamer(domain.ModeK8s, f.k8s)
	f.writer.SetStreamer(domain.ModeDocker, f.docker)
	return f
}

func appWithDisk(id string) *apphost.App {
	return &apphost.App{ID: id, ProjectID: heldTestDatabase, Disk: &apphost.AppDisk{MountPath: "/data", Size: "1Gi"}}
}

func unpack(t *testing.T, object []byte) map[string]string {
	t.Helper()
	zipped, err := gzip.NewReader(bytes.NewReader(object))
	if err != nil {
		t.Fatalf("the object is gzip: %v", err)
	}
	reader := tar.NewReader(zipped)
	files := map[string]string{}
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatalf("the object is a whole tar: %v", err)
		}
		body, _ := io.ReadAll(reader)
		files[header.Name] = string(body)
	}
}

func TestAnAppDiskIsHeldAsOneGzippedTarUnderItsContainer(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	record := f.records.only(t)
	wantKey := "app_disk/" + heldTestContainer + "/" + heldTestApp + "/" + record.start.ID + ".tar.gz"
	if f.uploader.bucket != heldTestBucket || f.uploader.key != wantKey {
		t.Fatalf("uploaded %s/%s, want %s/%s", f.uploader.bucket, f.uploader.key, heldTestBucket, wantKey)
	}
	files := unpack(t, f.uploader.body)
	if files["./data.db"] != heldTestFiles["./data.db"] || files["./sub/note.txt"] != "hello" {
		t.Fatalf("the object holds the disk's files: %v", files)
	}
	start := record.start
	if record.status != "COMPLETED" || record.size != int64(len(f.uploader.body)) || start.Kind != HeldBackupKindAppDisk ||
		start.Type != HeldBackupTypeAppDisk || start.ServiceID != heldTestApp || start.DatabaseID != heldTestDatabase ||
		start.ContainerID != heldTestContainer || start.Location != "s3://"+heldTestBucket+"/"+wantKey {
		t.Fatalf("the record names the app and the object: %+v", start)
	}
}

func TestAnAppWithoutAVolumeIsRecordedAsHavingNoDiskNotAsFailed(t *testing.T) {
	f := newAppDiskFixture(t, true, &apphost.App{ID: "app-nodisk", ProjectID: heldTestDatabase})
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	record := f.records.only(t)
	if record.status != "COMPLETED" || record.start.Type != HeldBackupTypeAppNoDisk || record.start.Location != "" || record.size != 0 ||
		record.start.ServiceID != "app-nodisk" || record.start.Kind != HeldBackupKindAppDisk {
		t.Fatalf("no volume, nothing to keep, and said so: %+v", record)
	}
	if f.k8s.streamed != 0 || len(f.k8s.asked) != 0 || f.uploader.key != "" {
		t.Fatal("nothing is read or stored for an app without a volume")
	}
}

func TestAnAppWhoseVolumeWasNeverMadeIsRecordedAsHavingNoDisk(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.k8s.exists = false
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if record := f.records.only(t); record.status != "COMPLETED" || record.start.Type != HeldBackupTypeAppNoDisk || f.k8s.streamed != 0 {
		t.Fatalf("a disk that was never created holds nothing: %+v", record)
	}
}

// A disk whose existence cannot be read is not "no disk" and not a final failure: the step fails and the removal retries.
func TestAVolumeThatCannotBeFoundOutAboutStopsTheStepWithNoFailedRecord(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.k8s.existsErr = errors.New("api server down")
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err == nil || !strings.Contains(err.Error(), "api server down") {
		t.Fatalf("the step fails: %v", err)
	}
	if len(f.records.records) != 0 || f.k8s.streamed != 0 {
		t.Fatalf("nothing is recorded as final: %d records", len(f.records.records))
	}
}

func TestEveryAppOfTheProjectIsHeldItsOwnWay(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk("app-a"), &apphost.App{ID: "app-b", ProjectID: heldTestDatabase}, appWithDisk("app-c"))
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	types := map[string]string{}
	for _, record := range f.records.records {
		types[record.start.ServiceID] = record.start.Type + "/" + record.status
	}
	want := map[string]string{"app-a": "app_disk_tar/COMPLETED", "app-b": "app_no_disk/COMPLETED", "app-c": "app_disk_tar/COMPLETED"}
	for app, got := range want {
		if types[app] != got {
			t.Fatalf("%s: %s, want %s (%v)", app, types[app], got, types)
		}
	}
}

// The app's data has no other copy, so what may pass is retried by the removal (its step fails, no final record) and
// only what cannot is recorded FAILED, with the removal going on. Each transient case has its definitive pair below.
func TestATransientFailureFailsTheStepAndLeavesNoFailedRecord(t *testing.T) {
	for name, cause := range map[string]error{
		"claim still held":     k8s.ErrAppDiskBusy,
		"pod or exec":          fmt.Errorf("%w: read the disk: connection reset", k8s.ErrAppDiskJob),
		"deadline":             context.DeadlineExceeded,
		"wrapped by docker":    fmt.Errorf("%w: copy the disk: %w", k8s.ErrAppDiskJob, errors.New("engine gone")),
		"unexplained":          errors.New("something nobody classified"),
		"cleanup":              fmt.Errorf("%w: a pod remains", k8s.ErrAppPodsRemain),
		"stream dropped":       fmt.Errorf("%w: tar: %w", k8s.ErrAppDiskJob, errHeldBackupIncomplete),
		"tar killed (SIGKILL)": utilexec.CodeExitError{Err: errors.New("command terminated with exit code 137"), Code: 137},
		"shell cannot run":     utilexec.CodeExitError{Err: errors.New("command terminated with exit code 126"), Code: 126},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
			f.k8s.err = cause
			err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s))
			if err == nil || !errors.Is(err, errHeldTransient) {
				t.Fatalf("the step fails so the removal retries: %v", err)
			}
			if record := f.records.only(t); record.status != "RUNNING" || f.uploader.key != "" {
				t.Fatalf("no final record, no object: %+v", record)
			}
		})
	}
}

func TestADefiniteFailureIsRecordedFailedAndTheRemovalGoesOn(t *testing.T) {
	for name, cause := range map[string]error{
		"tar exited non-zero": utilexec.CodeExitError{Err: errors.New("command terminated with exit code 1"), Code: 1},
		"tar exited 2":        utilexec.CodeExitError{Err: errors.New("command terminated with exit code 2"), Code: 2},
		"over the cap":        fmt.Errorf("%w: copy the disk: %w", k8s.ErrAppDiskJob, errHeldBackupTooBig),
		"tar not whole":       fmt.Errorf("%w: read the tar", errTarIncomplete),
		"stream without mark": errHeldBackupIncomplete,
	} {
		t.Run(name, func(t *testing.T) {
			f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
			f.k8s.err = cause
			if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
				t.Fatalf("a final failure does not stop the removal: %v", err)
			}
			record := f.records.only(t)
			if record.status != "FAILED" || f.uploader.key != "" || !strings.HasPrefix(record.reason, heldFinalPrefix) {
				t.Fatalf("a final reason, so a retry does not read it again: %+v, stored %q", record, f.uploader.key)
			}
		})
	}
}

// On Kubernetes a stream that ends without its mark is a dropped exec, which may pass; the same bytes read through the
// pod streamer end the step for a retry, and tar's own exit status is final.
func TestADroppedExecStreamIsRetriedAndTarsExitIsFinal(t *testing.T) {
	dropped := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	dropped.writer.SetStreamer(domain.ModeK8s, NewPodAppDiskStreamer(&fakeDiskPods{out: diskTar(t, heldTestFiles), cut: 3, exists: true}, k8s.DiskJobOptions{Image: "tools"}))
	if err := dropped.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); !errors.Is(err, errHeldTransient) {
		t.Fatalf("a dropped stream is retried: %v", err)
	}
	if dropped.records.only(t).status != "RUNNING" {
		t.Fatal("no final record")
	}
	exited := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	exited.writer.SetStreamer(domain.ModeK8s, NewPodAppDiskStreamer(&fakeDiskPods{out: []byte("x"), exists: true,
		err: utilexec.CodeExitError{Err: errors.New("command terminated with exit code 1"), Code: 1}}, k8s.DiskJobOptions{Image: "tools"}))
	if err := exited.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatalf("tar failing is final and the removal goes on: %v", err)
	}
	if record := exited.records.only(t); record.status != "FAILED" || !strings.HasPrefix(record.reason, heldFinalPrefix) {
		t.Fatalf("%+v", record)
	}
}

func TestATarThatEndsBeforeItsEndBlocksIsNotStoredAsABackup(t *testing.T) {
	for name, cut := range map[string]int{"inside the end blocks": 700, "inside a file": 1024 + 800, "the end blocks only": 1024} {
		t.Run(name, func(t *testing.T) {
			f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
			f.k8s.cut = cut
			if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
				t.Fatal(err)
			}
			if record := f.records.only(t); record.status != "FAILED" || f.uploader.key != "" {
				t.Fatalf("a cut stream is a failed backup, never a whole one: %+v", record)
			}
		})
	}
}

func TestADiskOverTheSizeCapFailsAndOneAtTheCapCompletes(t *testing.T) {
	tarSize := int64(len(diskTar(t, heldTestFiles)))
	over := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	over.writer.SetMaxBytes(tarSize - 1)
	if err := over.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if record := over.records.only(t); record.status != "FAILED" || !strings.Contains(record.reason, "size cap") {
		t.Fatalf("%+v", record)
	}
	exact := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	exact.writer.SetMaxBytes(tarSize)
	if err := exact.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if record := exact.records.only(t); record.status != "COMPLETED" {
		t.Fatalf("a disk of exactly the cap is kept: %+v", record)
	}
}

func TestAStoreThatRefusesTheObjectFailsTheStepForARetry(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.uploader.failAfter = 10
	err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s))
	if !errors.Is(err, errHeldTransient) || !strings.Contains(err.Error(), "bucket went away") {
		t.Fatalf("%v", err)
	}
	if record := f.records.only(t); record.status != "RUNNING" {
		t.Fatalf("not final: %+v", record)
	}
}

func TestAStoreThatCannotBeOpenedFailsTheStepForARetry(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.writer.open = func(context.Context, *domain.S3Credentials) (ObjectUploader, error) { return nil, errors.New("dns") }
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); !errors.Is(err, errHeldTransient) {
		t.Fatalf("%v", err)
	}
	if f.records.only(t).status != "RUNNING" {
		t.Fatal("not final")
	}
}

func TestAnAppDiskOnASingleHostUsesTheHostsStreamer(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeDocker)); err != nil {
		t.Fatal(err)
	}
	if f.docker.streamed != 1 || f.k8s.streamed != 0 || f.records.only(t).status != "COMPLETED" {
		t.Fatalf("docker %d, k8s %d", f.docker.streamed, f.k8s.streamed)
	}
}

func TestAHostWithNoWayToReadDisksFailsTheBackupOfAnAppWithOne(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.writer.streamers = map[domain.DeploymentMode]AppDiskStreamer{}
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if record := f.records.only(t); record.status != "FAILED" || !strings.Contains(record.reason, "no way to read") {
		t.Fatalf("never silently skipped: %+v", record)
	}
}

func TestNoBackupStoreFailsTheBackupOfAnAppDiskInsteadOfSkippingIt(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.writer.storage = StaticBackupStorage(nil)
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if record := f.records.only(t); record.status != "FAILED" || !strings.Contains(record.reason, "backup store") || f.k8s.streamed != 0 {
		t.Fatalf("%+v", record)
	}
}

func TestADatabaseOutsideAnyContainerGetsNoAppDiskBackup(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.writer.homes = fakeHomes{}
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(f.records.records) != 0 {
		t.Fatal("nothing is held for a database no container holds")
	}
}

// A list of apps that cannot be read must not become "no apps": the step fails and the removal retries it.
func TestAListOfAppsThatCannotBeReadStopsTheStep(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.apps.err = errors.New("store down")
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err == nil {
		t.Fatal("want the failure back")
	}
	if len(f.records.records) != 0 {
		t.Fatal("nothing is recorded")
	}
}

func TestARecordThatCannotBeWrittenStopsTheAppDiskStep(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.records.beginErr = errors.New("platform db down")
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err == nil {
		t.Fatal("want the store failure back")
	}
	if f.k8s.streamed != 0 {
		t.Fatal("nothing is read without a record")
	}
}

func TestAnAppDiskThatLeftItsContainerMeanwhileIsSkipped(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.records.beginErr = storage.ErrHeldBackupServiceGone
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil || f.k8s.streamed != 0 {
		t.Fatalf("%v", err)
	}
}

func TestACompletedAppDiskBackupIsNotTakenAgain(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.records.completed = true
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	if len(f.records.records) != 0 || f.k8s.streamed != 0 {
		t.Fatal("a retried removal does not read the disk twice")
	}
}

// One app's failure must not stop the others from being held.
func TestOneAppsFailureDoesNotStopTheOthers(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk("app-a"), appWithDisk("app-b"))
	f.records.failBeginFor = "app-a"
	err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s))
	if err == nil {
		t.Fatal("the app whose record could not be written is reported")
	}
	if len(f.records.records) != 1 || f.k8s.streamed != 1 {
		t.Fatalf("app-b is held: %d records, %d reads", len(f.records.records), f.k8s.streamed)
	}
}

func TestAStoreThatRefusesTheObjectAfterTheWholeDiskWasSentFailsTheStepForARetry(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.uploader.failAtEnd = errors.New("commit refused")
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); !errors.Is(err, errHeldTransient) {
		t.Fatalf("%v", err)
	}
	if f.records.only(t).status != "RUNNING" {
		t.Fatal("not final")
	}
}

// A read that is still going when the store has given up is stopped, not run to the end of the disk.
type slowDiskStreamer struct{ fakeDiskStreamer }

func (s *slowDiskStreamer) StreamAppDisk(ctx context.Context, _, _ string, _ apphost.AppDisk, dst io.Writer) error {
	_, _ = dst.Write(s.out[:100])
	<-ctx.Done()
	return ctx.Err()
}

func TestADeadStoreStopsTheReadOfTheDisk(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.writer.SetStreamer(domain.ModeK8s, &slowDiskStreamer{fakeDiskStreamer{out: diskTar(t, heldTestFiles), exists: true}})
	f.uploader.failAfter = 10
	done := make(chan error, 1)
	go func() { done <- f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)) }()
	select {
	case err := <-done:
		if !errors.Is(err, errHeldTransient) {
			t.Fatalf("%v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the read went on after the store refused the object")
	}
}

// Tar's stderr carries tenant file names. A reason the database would refuse must not be what keeps the step failing.
func TestAReasonWithInvalidUTF8OrNULIsMadeSafeBeforeItIsRecorded(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.k8s.err = utilexec.CodeExitError{Err: errors.New("tar: bad\xff\xfe name\x00 here: permission denied"), Code: 1}
	if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
		t.Fatal(err)
	}
	record := f.records.only(t)
	if !utf8.ValidString(record.reason) || strings.ContainsRune(record.reason, 0) || !strings.Contains(record.reason, "permission denied") || !strings.HasPrefix(record.reason, heldFinalPrefix) {
		t.Fatalf("%q", record.reason)
	}
}

func TestADiskNothingCouldReadIsRecordedAsSkippedSoARetryLeavesItBe(t *testing.T) {
	noStore := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	noStore.writer.storage = StaticBackupStorage(nil)
	noReader := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	noReader.writer.streamers = map[domain.DeploymentMode]AppDiskStreamer{}
	for name, f := range map[string]*appDiskFixture{"no store": noStore, "no reader": noReader} {
		if err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if record := f.records.only(t); !strings.HasPrefix(record.reason, heldSkippedPrefix) {
			t.Fatalf("%s: %q", name, record.reason)
		}
	}
}

// A cluster that refuses the reader pod (pod security, quota) stops the step with a reason a customer may read, and
// keeps the project: no final record, no object, and the cluster's own words stay out of the error.
func TestAPodTheClusterRefusesStopsTheStepWithASafeReasonAndKeepsTheProject(t *testing.T) {
	f := newAppDiskFixture(t, true, appWithDisk(heldTestApp))
	f.k8s.err = fmt.Errorf("read the disk of app x: %w", &k8s.PodRefusedError{Kind: k8s.RefusedBySecurity,
		Detail: `pods "app-disk-read-x-abc" is forbidden: violates PodSecurity "baseline:latest" in namespace org1-p1`})
	err := f.writer.Write(context.Background(), heldTestInstance(domain.ModeK8s))
	if err == nil || !errors.Is(err, errHeldTransient) {
		t.Fatalf("the step fails so the project is kept and the removal retries: %v", err)
	}
	want := fmt.Sprintf(HeldDiskRefusedFormat, k8s.RefusedBySecurity)
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %q, want it to say %q", err, want)
	}
	for _, internal := range []string{"app-disk-read", "PodSecurity", "org1-p1", "baseline"} {
		if strings.Contains(err.Error(), internal) {
			t.Errorf("%q leaks %q", err, internal)
		}
	}
	if record := f.records.only(t); record.status != "RUNNING" || f.uploader.key != "" {
		t.Fatalf("no final record and no object, so a retry still takes the copy: %+v", record)
	}
}
