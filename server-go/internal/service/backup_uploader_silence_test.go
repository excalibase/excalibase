package service

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const testStoreSilence = 3 * time.Second

// Where a store stops answering. From then on it answers nothing, the clean-up included.
const (
	hangNever = iota
	hangAtTheFirstByte
	hangInTheMiddle
	hangAtTheLastStep
	hangOnEveryPut
	hangAfterReadingAPart
)

type stallingStore struct {
	hangAt    int
	silence   time.Duration // zero is testStoreSilence
	slowPart  time.Duration // how long reading one part takes
	answers   chan struct{} // closed: a held request is answered after all
	quit      chan struct{}
	hung      atomic.Bool
	held      atomic.Int32
	completed atomic.Int32
	mu        sync.Mutex
	requests  []string
}

func (s *stallingStore) stops(r *http.Request) bool {
	q := r.URL.Query()
	part := q.Get("partNumber")
	switch s.hangAt {
	case hangAtTheFirstByte:
		return true
	case hangInTheMiddle:
		return part != "" && part != "1"
	case hangAtTheLastStep:
		return r.Method == http.MethodPost && q.Has("uploadId")
	case hangOnEveryPut:
		return r.Method == http.MethodPut
	case hangAfterReadingAPart:
		if part == "" || part == "1" {
			return false
		}
		_, _ = io.Copy(io.Discard, r.Body)
		return true
	}
	return false
}

func (s *stallingStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+r.URL.RequestURI())
	s.mu.Unlock()
	// The start-segment note is a small object of its own; only an everywhere-hung store holds it.
	if s.hung.Load() || s.stops(r) {
		s.hung.Store(true)
		s.held.Add(1)
		select {
		case <-s.answers:
		case <-s.quit:
			panic(http.ErrAbortHandler) // drop the connection: returning would answer 200
		}
	}
	s.answer(w, r)
}

func (s *stallingStore) answer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet:
		fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
	case r.Method == http.MethodPost && q.Has("uploads"):
		fmt.Fprint(w, `<InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>u1</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == http.MethodPost:
		_, _ = io.Copy(io.Discard, r.Body)
		s.completed.Add(1)
		fmt.Fprint(w, `<CompleteMultipartUploadResult><ETag>"e"</ETag></CompleteMultipartUploadResult>`)
	case r.Method == http.MethodPut:
		s.read(r.Body, q.Has("partNumber"))
		w.Header().Set("ETag", `"e"`)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	}
}

// read takes a part slowly and steadily, when asked to.
func (s *stallingStore) read(body io.Reader, part bool) {
	const steps = 10
	chunk := make([]byte, 5<<20/steps)
	for part && s.slowPart > 0 {
		if _, err := io.ReadFull(body, chunk); err != nil {
			break
		}
		time.Sleep(s.slowPart / steps)
	}
	_, _ = io.Copy(io.Discard, body)
}

func (s *stallingStore) saw(prefix, contains string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.requests {
		if strings.HasPrefix(r, prefix) && strings.Contains(r, contains) {
			return true
		}
	}
	return false
}

func newStallingStore(t *testing.T, s *stallingStore) *AWSS3Uploader {
	t.Helper()
	s.quit = make(chan struct{})
	if s.answers == nil {
		s.answers = make(chan struct{})
	}
	srv := httptest.NewServer(s)
	t.Cleanup(func() { close(s.quit); srv.CloseClientConnections(); srv.Close() })
	up, err := NewAWSS3Uploader(context.Background(), AWSS3UploaderConfig{AccessKeyID: "k", SecretAccessKey: "s",
		Endpoint: srv.URL, UsePathStyle: true, silence: cmp.Or(s.silence, testStoreSilence)})
	if err != nil {
		t.Fatal(err)
	}
	return up
}

type sizedRunner struct {
	fakeBackupRunner
	size int
	err  error
}

func (r *sizedRunner) BasebackupTo(_ context.Context, _ *domain.DatabaseInstance, dst io.Writer) error {
	chunk := make([]byte, 1<<20)
	_, _ = rand.Read(chunk)
	for sent := 0; sent < r.size; sent += len(chunk) {
		if _, err := dst.Write(chunk); err != nil {
			return fmt.Errorf("read backup stream: %w", err)
		}
	}
	return r.err
}

func backupInstance(project string) *domain.DatabaseInstance {
	on := true
	return &domain.DatabaseInstance{ProjectID: project, Namespace: "c1", BackupEnabled: &on}
}

// pauseBesideAnother is a pause that backs up through adapter, and another project waiting to be resumed.
func pauseBesideAnother(t *testing.T, adapter *DockerBackupAdapter) (chan error, chan error) {
	t.Helper()
	f := newObservedPause(t)
	backups := adapterBackups{f.backups, adapter, backupInstance(observedPauseProject), make(chan error, 1)}
	svc := NewPauseService(PauseServiceConfig{Instances: f.store, Backups: backups,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: f.pauser}, Replication: &restartRecorder{log: &f.pauser.log}})
	if err := f.store.Create(&domain.DatabaseInstance{ProjectID: "other", OrgID: "org", Namespace: "other", DeploymentMode: domain.ModeK8s, Status: "PAUSED"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartPause(context.Background(), observedPauseProject, domain.PauseReasonManual, nil); err != nil {
		t.Fatal(err)
	}
	resumed := make(chan error, 1)
	go func() { resumed <- svc.Resume(context.Background(), "other") }()
	return backups.ended, resumed
}

// One limit of silence and the short clean-up: three tries of the limit would not fit.
const hungBackupEnds = 2 * testStoreSilence

// A whole backup has more to do than one upload, and shares the machine under the race detector. It ends after
// about 1.2 limits; a clean-up or a note given the full limit would take more than 2.
const (
	pauseSilence    = 2 * testStoreSilence
	pauseBackupEnds = pauseSilence * 7 / 4
)

func TestAHungStoreEndsTheBackupAndLetsAnotherProjectResume(t *testing.T) {
	for name, at := range map[string]int{"at the first byte": hangAtTheFirstByte, "in the middle": hangInTheMiddle,
		"at the last step": hangAtTheLastStep, "after reading a part": hangAfterReadingAPart} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			backUpToAHungStore(t, at)
		})
	}
}

func backUpToAHungStore(t *testing.T, at int) {
	t.Helper()
	adapter, _, _, _, records := setupDockerAdapter(t)
	store := &stallingStore{hangAt: at, silence: pauseSilence}
	adapter.uploader = newStallingStore(t, store)
	adapter.runner = &sizedRunner{size: 12 << 20}
	// A database that says which segment it writes, so the backup notes it in the store first.
	adapter.SetDockerClient(&fakeDockerClientForAdapter{walName: segment})
	ended, resumed := pauseBesideAnother(t, adapter)
	endsThenResumes(t, ended, resumed)
	saved, _ := records.ListByProject(context.Background(), observedPauseProject)
	if len(saved) != 1 || saved[0].Status != "FAILED" {
		t.Errorf("records %+v", saved)
	}
	if (at == hangInTheMiddle || at == hangAfterReadingAPart) && !store.saw(http.MethodDelete, "uploadId=u1") {
		t.Errorf("the parts were not given up: %v", store.requests)
	}
}

func endsThenResumes(t *testing.T, ended, resumed chan error) {
	t.Helper()
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "upload") {
			t.Errorf("the backup ended with %v", err)
		}
	case <-time.After(pauseBackupEnds):
		t.Fatalf("the backup still waits for the store after %s", pauseBackupEnds)
	}
	select {
	case err := <-resumed:
		if err != nil {
			t.Errorf("resume of the other project: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the other project's resume still waits 10s after the backup ended")
	}
}

func TestASlowStoreThatKeepsMovingIsLeftAlone(t *testing.T) {
	up := newStallingStore(t, &stallingStore{slowPart: 2 * time.Second})
	at := time.Now()
	// Three rounds of five parts: twice the limit in all, never silent for it.
	if _, err := up.Upload(context.Background(), "b", "k", bytes.NewReader(make([]byte, 75<<20))); err != nil {
		t.Fatalf("Upload after %s: %v", time.Since(at), err)
	}
	if took := time.Since(at); took < testStoreSilence {
		t.Fatalf("the upload took only %s, so it proves nothing", took)
	}
}

func TestASlowDownloadThatKeepsMovingIsLeftAlone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		for range 5 {
			_, _ = w.Write([]byte("wal"))
			w.(http.Flusher).Flush()
			time.Sleep(testStoreSilence / 3)
		}
	}))
	t.Cleanup(srv.Close)
	up, err := NewAWSS3Uploader(context.Background(), AWSS3UploaderConfig{AccessKeyID: "k", SecretAccessKey: "s",
		Endpoint: srv.URL, UsePathStyle: true, silence: testStoreSilence})
	if err != nil {
		t.Fatal(err)
	}
	body, err := up.Download(context.Background(), "b", "k")
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	if got, err := io.ReadAll(body); err != nil || string(got) != strings.Repeat("wal", 5) {
		t.Errorf("read %q: %v", got, err)
	}
}

func TestAStoreThatComesBackWhileTheUploadWaitsTakesIt(t *testing.T) {
	store := &stallingStore{hangAt: hangInTheMiddle, answers: make(chan struct{})}
	up := newStallingStore(t, store)
	go func() {
		for store.held.Load() == 0 {
			time.Sleep(20 * time.Millisecond)
		}
		time.Sleep(testStoreSilence / 3)
		close(store.answers)
	}()
	if _, err := up.Upload(context.Background(), "b", "k", bytes.NewReader(make([]byte, 12<<20))); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if store.completed.Load() != 1 {
		t.Errorf("completed %d times", store.completed.Load())
	}
}

func TestAHungUploadDoesNotEndAnotherProjectsBackup(t *testing.T) {
	up := newStallingStore(t, &stallingStore{})
	hung := newStallingStore(t, &stallingStore{hangAt: hangAtTheFirstByte})
	failed := make(chan error, 1)
	go func() {
		_, err := hung.Upload(context.Background(), "b", "one", bytes.NewReader(make([]byte, 12<<20)))
		failed <- err
	}()
	// The same uploader serves both, so the second goes through while the first still waits.
	if _, err := up.Upload(context.Background(), "b", "two", bytes.NewReader(make([]byte, 12<<20))); err != nil {
		t.Errorf("the other upload: %v", err)
	}
	select {
	case err := <-failed:
		if err == nil {
			t.Error("the hung upload succeeded")
		}
	case <-time.After(hungBackupEnds):
		t.Fatal("the hung upload still waits")
	}
}

func TestASweepOnAHungStoreEndsAndRaisesTheShippingAlert(t *testing.T) {
	adapter, store, _, _, _ := setupDockerAdapter(t)
	adapter.uploader = newStallingStore(t, &stallingStore{hangAt: hangOnEveryPut})
	adapter.SetDockerClient(&fakeDockerClientForAdapter{walArchive: map[string][]byte{"000000010000000000000001": []byte("wal")}})
	inst := backupInstance("hung-wal")
	inst.OrgID, inst.Status, inst.DBType, inst.DeploymentMode = "org", string(domain.StatusActive), domain.PostgreSQL, domain.ModeDocker
	if err := store.Create(inst); err != nil {
		t.Fatal(err)
	}
	alerting := NewAlertingService(t.TempDir() + "/alerts.json")
	sweep := NewHostPostgresWALSweep(adapter, store, leadsAlways{})
	sweep.SetAlerts(alerting, nil, 0, time.Now)
	swept := make(chan struct{})
	go func() { sweep.Sweep(context.Background()); close(swept) }()
	select {
	case <-swept:
	case <-time.After(hungBackupEnds):
		t.Fatal("the sweep still waits for the store")
	}
	for _, open := range alerting.GetActiveAlerts() {
		if open.Metric == shippingMetricPrefix+"hung-wal" {
			return
		}
	}
	t.Errorf("no shipping alert: %+v", alerting.GetActiveAlerts())
}

func TestACancelledUploadStillGivesUpItsParts(t *testing.T) {
	store := &stallingStore{hangAt: hangInTheMiddle}
	up := newStallingStore(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for store.held.Load() == 0 {
			time.Sleep(20 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := up.Upload(ctx, "b", "k", bytes.NewReader(make([]byte, 12<<20))); err == nil {
		t.Fatal("the cancelled upload succeeded")
	}
	if !store.saw(http.MethodDelete, "uploadId=u1") {
		t.Errorf("the parts were not given up: %v", store.requests)
	}
}

type fullUploader struct{ *fakeS3Uploader }

func (fullUploader) Upload(context.Context, string, string, io.Reader) (int64, error) {
	return 0, errors.New("the store is full")
}

func TestABackupWhoseDatabaseAndStoreBothFailNamesBoth(t *testing.T) {
	adapter, _, _, fake, _ := setupDockerAdapter(t)
	adapter.uploader = fullUploader{fake}
	adapter.runner = &sizedRunner{err: errors.New("the database died")}
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)
	_, err := adapter.TriggerManual(context.Background(), backupInstance("both"))
	if err == nil || !strings.Contains(err.Error(), "the database died") {
		t.Errorf("TriggerManual = %v", err)
	}
	if !strings.Contains(logged.String(), "the store is full") {
		t.Errorf("the store's error is written nowhere: %q", logged.String())
	}
}
