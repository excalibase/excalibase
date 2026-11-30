package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakeBackupRunner emulates `pg_basebackup` streaming. Captures the
// inst it was called for so tests can assert dispatch passed the
// right project context.
type fakeBackupRunner struct {
	mu              sync.Mutex
	payload         []byte // bytes the runner writes to dst on BasebackupTo
	failBackup      error
	failRestore     error
	lastBackupInst  string // ProjectID
	lastRestoreInst string
	restoreSink     bytes.Buffer
}

func (f *fakeBackupRunner) BasebackupTo(_ context.Context, inst *domain.DatabaseInstance, dst io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastBackupInst = inst.ProjectID
	if f.failBackup != nil {
		return f.failBackup
	}
	if len(f.payload) == 0 {
		f.payload = []byte("base-backup-tar-bytes")
	}
	_, err := dst.Write(f.payload)
	return err
}

func (f *fakeBackupRunner) RestoreFrom(_ context.Context, inst *domain.DatabaseInstance, src io.Reader) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastRestoreInst = inst.ProjectID
	if f.failRestore != nil {
		return f.failRestore
	}
	if _, err := io.Copy(&f.restoreSink, src); err != nil {
		return err
	}
	return nil
}

// fakeS3Uploader records uploads in memory keyed by `bucket/key`.
type fakeS3Uploader struct {
	mu      sync.Mutex
	objects map[string][]byte
	failOn  string // key prefix that should fail
	aborted []string
}

func newFakeS3Uploader() *fakeS3Uploader {
	return &fakeS3Uploader{objects: make(map[string][]byte)}
}

func (u *fakeS3Uploader) Upload(_ context.Context, bucket, key string, body io.Reader) (int64, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.failOn != "" && strings.HasPrefix(key, u.failOn) {
		u.aborted = append(u.aborted, bucket+"/"+key)
		return 0, errors.New("upload failed")
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return 0, err
	}
	u.objects[bucket+"/"+key] = data
	return int64(len(data)), nil
}

func (u *fakeS3Uploader) Download(_ context.Context, bucket, key string) (io.ReadCloser, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	data, ok := u.objects[bucket+"/"+key]
	if !ok {
		return nil, errors.New("not found")
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (u *fakeS3Uploader) Delete(_ context.Context, bucket, key string) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.objects, bucket+"/"+key)
	return nil
}

func (u *fakeS3Uploader) List(_ context.Context, bucket, prefix string) ([]S3Object, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := []S3Object{}
	for k, v := range u.objects {
		full := strings.TrimPrefix(k, bucket+"/")
		if strings.HasPrefix(full, prefix) {
			out = append(out, S3Object{Key: full, SizeBytes: int64(len(v))})
		}
	}
	return out, nil
}

// fakeBackupRecordStore is a thread-safe in-memory BackupRecordStore.
type fakeBackupRecordStore struct {
	mu      sync.Mutex
	records []domain.BackupRecord
}

func (s *fakeBackupRecordStore) Save(_ context.Context, r *domain.BackupRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, existing := range s.records {
		if existing.ID == r.ID {
			s.records[i] = *r
			return nil
		}
	}
	s.records = append(s.records, *r)
	return nil
}

func (s *fakeBackupRecordStore) ListByProject(_ context.Context, projectID string) ([]domain.BackupRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []domain.BackupRecord{}
	for _, r := range s.records {
		if r.ProjectID == projectID {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *fakeBackupRecordStore) DeleteByProject(_ context.Context, projectID string) error {
	return s.deleteWhere(func(r domain.BackupRecord) bool { return r.ProjectID == projectID })
}

func (s *fakeBackupRecordStore) InProgressProjects(context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	for _, r := range s.records {
		if r.Status == backupStatusInProgress {
			out[r.ProjectID] = true
		}
	}
	return out, nil
}

func (s *fakeBackupRecordStore) DeleteThrough(_ context.Context, projectID string, through time.Time) error {
	return s.deleteWhere(func(r domain.BackupRecord) bool {
		at, err := time.Parse(time.RFC3339, r.Timestamp)
		return r.ProjectID == projectID && err == nil && !at.After(through)
	})
}

func (s *fakeBackupRecordStore) DeleteRecords(_ context.Context, projectID string, ids []string) error {
	doomed := map[string]bool{}
	for _, id := range ids {
		doomed[id] = true
	}
	return s.deleteWhere(func(r domain.BackupRecord) bool { return r.ProjectID == projectID && doomed[r.ID] })
}

func (s *fakeBackupRecordStore) deleteWhere(doomed func(domain.BackupRecord) bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.records[:0:0]
	for _, r := range s.records {
		if !doomed(r) {
			kept = append(kept, r)
		}
	}
	s.records = kept
	return nil
}

func (s *fakeBackupRecordStore) UpdateStatus(_ context.Context, id, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.records {
		if s.records[i].ID == id {
			s.records[i].Status = status
			return nil
		}
	}
	return errors.New("not found")
}

func setupDockerAdapter(t *testing.T) (*DockerBackupAdapter, *storage.FileSystemStore, *fakeBackupRunner, *fakeS3Uploader, *fakeBackupRecordStore) {
	t.Helper()
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	runner := &fakeBackupRunner{}
	uploader := newFakeS3Uploader()
	records := &fakeBackupRecordStore{}
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{
		Runner:   runner,
		Uploader: uploader,
		Records:  records,
		Bucket:   "test-backups",
	})
	adapter.SetDatabaseProbe(alwaysAnswers{})
	adapter.SetRestorePlanSource(enterprisePlan())
	store.Create(&domain.DatabaseInstance{
		ProjectID:       "dk-1",
		OrgID:           "org",
		Namespace:       "excalibase-dk-1-postgres",
		DatabaseName:    "app",
		Username:        "app",
		Password:        "pw",
		DeploymentMode:  domain.ModeDocker,
		Status:          "ACTIVE",
		PostgresVersion: "17",
	})
	return adapter, store, runner, uploader, records
}

func TestDockerAdapter_TriggerManual_RunsBasebackup(t *testing.T) {
	adapter, store, runner, _, _ := setupDockerAdapter(t)
	inst, _ := store.FindByProjectID("dk-1")

	runner.payload = []byte("test-backup-content")

	ref, err := adapter.TriggerManual(context.Background(), inst)
	if err != nil {
		t.Fatalf("TriggerManual: %v", err)
	}
	if runner.lastBackupInst != "dk-1" {
		t.Errorf("runner not called for dk-1: got %q", runner.lastBackupInst)
	}
	if ref.ID == "" {
		t.Errorf("ref.ID is empty")
	}
	if ref.ProjectID != "dk-1" {
		t.Errorf("ref.ProjectID: %s", ref.ProjectID)
	}
	if ref.Status != "COMPLETED" {
		t.Errorf("ref.Status: got %q, want COMPLETED", ref.Status)
	}
	if ref.SizeBytes != int64(len(runner.payload)) {
		t.Errorf("ref.SizeBytes: got %d, want %d", ref.SizeBytes, len(runner.payload))
	}
}

func TestDockerAdapter_TriggerManual_UploadsToCorrectS3Prefix(t *testing.T) {
	adapter, store, _, uploader, _ := setupDockerAdapter(t)
	inst, _ := store.FindByProjectID("dk-1")

	ref, err := adapter.TriggerManual(context.Background(), inst)
	if err != nil {
		t.Fatalf("TriggerManual: %v", err)
	}
	expectedKey := "test-backups/backups/dk-1/manual/" + ref.ID + ".tar.gz"
	found := false
	for k := range uploader.objects {
		if k == expectedKey {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected upload key %q, got: %v", expectedKey, mapKeys(uploader.objects))
	}
}

func TestDockerAdapter_TriggerManual_PersistsBackupRecord(t *testing.T) {
	adapter, store, _, _, records := setupDockerAdapter(t)
	inst, _ := store.FindByProjectID("dk-1")

	ref, err := adapter.TriggerManual(context.Background(), inst)
	if err != nil {
		t.Fatalf("TriggerManual: %v", err)
	}
	got, _ := records.ListByProject(context.Background(), "dk-1")
	if len(got) != 1 {
		t.Fatalf("expected 1 record, got %d", len(got))
	}
	if got[0].ID != ref.ID {
		t.Errorf("record id: got %q, want %q", got[0].ID, ref.ID)
	}
	if got[0].Status != "COMPLETED" {
		t.Errorf("record status: got %q", got[0].Status)
	}
}

func TestDockerAdapter_TriggerManual_FailsBackupRunner_LeavesFailedRecord(t *testing.T) {
	adapter, store, runner, _, records := setupDockerAdapter(t)
	inst, _ := store.FindByProjectID("dk-1")
	runner.failBackup = errors.New("pg_basebackup boom")

	_, err := adapter.TriggerManual(context.Background(), inst)
	if err == nil {
		t.Fatal("expected error")
	}
	got, _ := records.ListByProject(context.Background(), "dk-1")
	if len(got) != 1 {
		t.Fatalf("expected 1 FAILED record, got %d", len(got))
	}
	if got[0].Status != "FAILED" {
		t.Errorf("record status: got %q, want FAILED", got[0].Status)
	}
}

func TestDockerAdapter_List_ReturnsRecordsFromStore(t *testing.T) {
	adapter, store, _, _, records := setupDockerAdapter(t)
	inst, _ := store.FindByProjectID("dk-1")

	records.Save(context.Background(), &domain.BackupRecord{ID: "r1", ProjectID: "dk-1", Status: "COMPLETED", Type: "MANUAL"})
	records.Save(context.Background(), &domain.BackupRecord{ID: "r2", ProjectID: "dk-1", Status: "IN_PROGRESS", Type: "SCHEDULED"})
	// Different project — must not appear
	records.Save(context.Background(), &domain.BackupRecord{ID: "other", ProjectID: "other-project", Status: "COMPLETED"})

	refs, err := adapter.List(context.Background(), inst)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(refs) != 2 {
		t.Errorf("expected 2 records for dk-1, got %d", len(refs))
	}
	for _, r := range refs {
		if r.ProjectID != "dk-1" {
			t.Errorf("IDOR: got record for project %q on dk-1 list", r.ProjectID)
		}
	}
}

func TestDockerAdapter_List_FiltersByProjectID_NotByRequest(t *testing.T) {
	// Even if the caller somehow passed a different project's instance,
	// the adapter must source the filter from inst.ProjectID, never from
	// any incoming request. This is the IDOR contract from §8.1.
	adapter, store, _, _, records := setupDockerAdapter(t)
	inst, _ := store.FindByProjectID("dk-1")
	records.Save(context.Background(), &domain.BackupRecord{ID: "secret", ProjectID: "victim", Status: "COMPLETED"})

	refs, _ := adapter.List(context.Background(), inst)
	for _, r := range refs {
		if r.ProjectID == "victim" {
			t.Errorf("List leaked records from another project: %+v", r)
		}
	}
}

// fakeDockerClientForAdapter is a tiny mock for the Phase 1 docker
// restore path. Records the lifecycle calls + the bytes copied in.
type fakeDockerClientForAdapter struct {
	firewallMu   sync.Mutex
	firewallDown bool
	createdName  string
	createdImg   string
	createdEnv   map[string]string
	limits       provisioner.ContainerLimits
	started      bool
	healthy      bool
	copyDst      string
	copyBytes    int64
	copyCalls    int
	failOn       string // "create" | "copy" | "start" | "health"
	// execCode is what ExecInContainer reports; non-zero stands for a
	// postgres that has not finished recovery.
	execCode int
	// walArchive is the container's /walarchive; nil has none.
	walArchive map[string][]byte
	execs      [][]string
	stdins     []string
	copyDsts   []string
	ports      map[string]string
	removed    []string
	// walName is the segment the database is writing.
	walName string
}

func (f *fakeDockerClientForAdapter) CreateContainer(_ context.Context, name, img string, env map[string]string, ports map[string]string, limits provisioner.ContainerLimits) (string, error) {
	if f.failOn == "create" {
		return "", errors.New("create failed")
	}
	f.limits = limits
	f.ports = ports
	f.createdName = name
	f.createdImg = img
	f.createdEnv = env
	return "container-" + name, nil
}
func (f *fakeDockerClientForAdapter) HostFirewallHealthy(context.Context) (bool, error) {
	f.firewallMu.Lock()
	defer f.firewallMu.Unlock()
	return !f.firewallDown, nil
}
func (f *fakeDockerClientForAdapter) createdContainerID() string { return "container-" + f.createdName }
func (f *fakeDockerClientForAdapter) setFirewallDown(down bool) {
	f.firewallMu.Lock()
	defer f.firewallMu.Unlock()
	f.firewallDown = down
}
func (f *fakeDockerClientForAdapter) StartContainer(_ context.Context, _ string) error {
	if healthy, _ := f.HostFirewallHealthy(context.Background()); !healthy {
		return provisioner.ErrHostFirewallDown
	}
	if f.failOn == "start" {
		return errors.New("start failed")
	}
	f.started = true
	return nil
}
func (f *fakeDockerClientForAdapter) StopContainer(_ context.Context, _ string) error { return nil }
func (f *fakeDockerClientForAdapter) RemoveContainer(_ context.Context, id string) error {
	f.removed = append(f.removed, id)
	return nil
}
func (f *fakeDockerClientForAdapter) ContainerStatus(_ context.Context, _ string) (string, error) {
	return "running", nil
}
func (f *fakeDockerClientForAdapter) WaitForHealthy(_ context.Context, _ string) error {
	if f.failOn == "health" {
		return errors.New("never healthy")
	}
	f.healthy = true
	return nil
}
func (f *fakeDockerClientForAdapter) ExecInContainer(_ context.Context, _ string, cmd []string) (int, error) {
	f.execs = append(f.execs, cmd)
	if len(cmd) > 2 && cmd[0] == "rm" {
		for _, path := range cmd[3:] {
			delete(f.walArchive, strings.TrimPrefix(path, "/walarchive/"))
		}
	}
	return f.execCode, nil
}
func (f *fakeDockerClientForAdapter) CopyToContainer(_ context.Context, _ string, dst string, content io.Reader) error {
	if f.failOn == "copy" {
		return errors.New("copy failed")
	}
	f.copyDst = dst
	f.copyDsts = append(f.copyDsts, dst)
	n, _ := io.Copy(io.Discard, content)
	f.copyBytes += n
	f.copyCalls++
	return nil
}

func (f *fakeDockerClientForAdapter) CreateContainerSpec(ctx context.Context, spec provisioner.ContainerSpec) (string, error) {
	return f.CreateContainer(ctx, spec.Name, spec.Image, spec.Env, spec.Ports, spec.Limits)
}
func (f *fakeDockerClientForAdapter) ContainerState(context.Context, string) (provisioner.ContainerState, error) {
	return provisioner.ContainerState{Found: true, Running: true}, nil
}
func (f *fakeDockerClientForAdapter) ExecInContainerStdin(_ context.Context, _ string, cmd []string, stdin string) (string, error) {
	f.execs = append(f.execs, cmd)
	f.stdins = append(f.stdins, stdin)
	if strings.Contains(stdin, pgroles.RoleSQLDoneMarker) {
		return pgroles.RoleSQLDoneMarker, nil
	}
	if strings.Contains(strings.Join(cmd, " "), "pg_walfile_name") {
		return f.walName + "\n", nil
	}
	if strings.Contains(strings.Join(cmd, " "), probeAuthTag) {
		return probeAnswer("f"), nil // the batched probe: excalibase_app reaches nothing, the schemas are clean
	}
	if strings.Contains(strings.Join(cmd, " "), "has_schema_privilege") {
		return "f\n", nil // the auth probe: excalibase_app reaches nothing there
	}
	return "", nil
}
func (f *fakeDockerClientForAdapter) CopyFromContainer(_ context.Context, _ string, _ string) (io.ReadCloser, error) {
	if f.failOn == "copyFrom" {
		return nil, errors.New("copy from failed")
	}
	if f.walArchive == nil {
		return io.NopCloser(strings.NewReader("")), nil
	}
	return io.NopCloser(bytes.NewReader(walArchiveTar(f.walArchive))), nil
}

// walArchiveTar is /walarchive as the engine's archive API returns it.
func walArchiveTar(files map[string][]byte) []byte {
	var raw bytes.Buffer
	writer := tar.NewWriter(&raw)
	_ = writer.WriteHeader(&tar.Header{Name: "walarchive/", Typeflag: tar.TypeDir, Mode: 0o700})
	for name, body := range files {
		_ = writer.WriteHeader(&tar.Header{Name: "walarchive/" + name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body))})
		_, _ = writer.Write(body)
	}
	_ = writer.Close()
	return raw.Bytes()
}

// minimalGzippedTar produces a one-entry tar.gz so tests have a real
// stream to push through CopyToContainer. The test fake just drains
// it; what matters is non-zero bytes through the pipeline.
func minimalGzippedTar(t *testing.T) []byte {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	body := []byte("PG_VERSION\n16\n")
	hdr := &tar.Header{Name: "PG_VERSION", Mode: 0644, Size: int64(len(body))}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	gw.Write(raw.Bytes())
	gw.Close()
	return gz.Bytes()
}

func TestDockerAdapter_Restore_HappyPath(t *testing.T) {
	adapter, store, _, uploader, records := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	dc := &fakeDockerClientForAdapter{}
	adapter.SetDockerClient(dc)
	adapter.SetProjectRegistrar(&fakeRegistrar{store: store})

	src, _ := store.FindByProjectID("dk-1")

	// Seed S3 with a base backup at the canonical Phase 1B key.
	tarGz := minimalGzippedTar(t)
	uploader.objects["test-backups/backups/dk-1/manual/backup-2026.tar.gz"] = tarGz
	records.Save(context.Background(), &domain.BackupRecord{
		ID: "backup-2026", ProjectID: "dk-1", Status: "COMPLETED", Type: "MANUAL",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})

	resp, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dk-restored", TargetProjectID: "dk-restored"})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if resp.ProjectID != "dk-restored" {
		t.Errorf("ProjectID: got %q", resp.ProjectID)
	}
	if dc.createdName == "" {
		t.Error("CreateContainer was never called")
	}
	if dc.copyDst != "/var/lib/postgresql/data" {
		t.Errorf("CopyToContainer dst: got %q, want /var/lib/postgresql/data", dc.copyDst)
	}
	if dc.copyBytes == 0 {
		t.Error("no bytes copied to container")
	}
	if !dc.started {
		t.Error("StartContainer never called")
	}
	if !dc.healthy {
		t.Error("WaitForHealthy never called")
	}
	// Registration owns the new row (see backup_adapter_registration_test.go);
	// here we only assert the source project is untouched.
	if got, _ := store.FindByProjectID("dk-1"); got == nil {
		t.Error("source instance was deleted (must remain)")
	}
}

func TestDockerAdapter_Restore_NoBaseBackup_Errors(t *testing.T) {
	adapter, store, _, _, _ := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	adapter.SetDockerClient(&fakeDockerClientForAdapter{})
	adapter.SetProjectRegistrar(&fakeRegistrar{store: store})
	src, _ := store.FindByProjectID("dk-1")

	// No BackupRecord, no S3 object → restore must error before
	// touching docker.
	_, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dk-fresh", TargetProjectID: "dk-fresh"})
	if err == nil {
		t.Fatal("expected error when no base backup exists")
	}
	if !strings.Contains(err.Error(), "backup") {
		t.Errorf("error should mention backup: %v", err)
	}
}

func TestDockerAdapter_Restore_NoDockerClient_Errors(t *testing.T) {
	adapter, store, _, _, _ := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	src, _ := store.FindByProjectID("dk-1")
	// Don't call SetDockerClient — should refuse rather than silently no-op.
	_, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dk-fresh", TargetProjectID: "dk-fresh"})
	if err == nil {
		t.Error("expected error when docker client not wired")
	}
}

func TestBuildRecoveryTar_NoTarget_ReturnsNil(t *testing.T) {
	got := buildRecoveryTar(domain.RestoreRequest{NewProjectName: "p", TargetProjectID: "p"})
	if got != nil {
		t.Errorf("no target should produce no recovery tar; got %d bytes", len(got))
	}
}

func TestBuildRecoveryTar_AllTargetKinds(t *testing.T) {
	now := time.Date(2026, 5, 6, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		req      domain.RestoreRequest
		wantSubs []string // substrings expected in postgresql.auto.conf
	}{
		{"time", domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: now}}, []string{"recovery_target_time = '2026-05-06 12:00:00.000000+00'", "recovery_target_action = 'promote'"}},
		{"xid", domain.RestoreRequest{TargetXID: "12345"}, []string{"recovery_target_xid = '12345'", "recovery_target_action"}},
		{"lsn", domain.RestoreRequest{TargetLSN: "0/1500000"}, []string{"recovery_target_lsn = '0/1500000'", "recovery_target_action"}},
		{"name", domain.RestoreRequest{TargetName: "before_bad"}, []string{"recovery_target_name = 'before_bad'", "recovery_target_action"}},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			assertRecoveryTar(t, buildRecoveryTar(c.req), c.wantSubs)
		})
	}
}

// assertRecoveryTar verifies a recovery tar contains recovery.signal plus a
// postgresql.auto.conf that includes every expected substring.
func assertRecoveryTar(t *testing.T, tarBytes []byte, wantSubs []string) {
	t.Helper()
	if tarBytes == nil {
		t.Fatal("expected non-nil tar")
	}
	files := readTarFiles(t, tarBytes)
	if _, ok := files["recovery.signal"]; !ok {
		t.Error("recovery.signal missing from tar")
	}
	autoConf, ok := files["postgresql.auto.conf"]
	if !ok {
		t.Fatal("postgresql.auto.conf missing from tar")
	}
	content := string(autoConf)
	for _, want := range wantSubs {
		if !strings.Contains(content, want) {
			t.Errorf("postgresql.auto.conf missing %q\n got: %q", want, content)
		}
	}
}

// readTarFiles extracts a tar archive into a map[name]contents for
// assertion convenience. Doesn't handle directories — the recovery
// tar only contains files.
func readTarFiles(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		buf := new(bytes.Buffer)
		_, _ = io.Copy(buf, tr)
		out[hdr.Name] = buf.Bytes()
	}
	return out
}

func TestDockerAdapter_Restore_WithTargetTime_WritesRecoveryTar(t *testing.T) {
	adapter, store, _, uploader, records := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	dc := &fakeDockerClientForAdapter{}
	adapter.SetDockerClient(dc)
	adapter.SetProjectRegistrar(&fakeRegistrar{store: store})

	src, _ := store.FindByProjectID("dk-1")
	uploader.objects["test-backups/backups/dk-1/manual/backup-pitr.tar.gz"] = minimalGzippedTar(t)
	records.Save(context.Background(), &domain.BackupRecord{
		ID: "backup-pitr", ProjectID: "dk-1", Status: "COMPLETED", Type: "MANUAL",
		Timestamp: time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339),
	})

	target := time.Now().UTC().Add(-1 * time.Hour)
	_, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{
		NewProjectName: "dk-pitr", TargetProjectID: "dk-pitr",
		TargetTime: &domain.ZonedTime{Time: target},
	})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	// PITR target → expect 2 CopyToContainer calls (base + recovery
	// config). No-target restore would be 1.
	if dc.copyCalls != 2 {
		t.Errorf("PITR restore should copy base+recovery=2 times, got %d", dc.copyCalls)
	}
}

func TestDockerAdapter_Restore_NoTarget_NoRecoveryTar(t *testing.T) {
	// Latest restore — only base copy, no recovery.signal.
	adapter, store, _, uploader, records := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	dc := &fakeDockerClientForAdapter{}
	adapter.SetDockerClient(dc)
	adapter.SetProjectRegistrar(&fakeRegistrar{store: store})

	src, _ := store.FindByProjectID("dk-1")
	uploader.objects["test-backups/backups/dk-1/manual/backup-latest.tar.gz"] = minimalGzippedTar(t)
	records.Save(context.Background(), &domain.BackupRecord{
		ID: "backup-latest", ProjectID: "dk-1", Status: "COMPLETED", Type: "MANUAL",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})

	_, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dk-latest", TargetProjectID: "dk-latest"})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if dc.copyCalls != 1 {
		t.Errorf("no-target restore should copy 1x (base only), got %d", dc.copyCalls)
	}
}

func TestDockerAdapter_Restore_RejectsCollidingProjectID(t *testing.T) {
	adapter, store, _, _, _ := setupDockerAdapter(t)
	inst, _ := store.FindByProjectID("dk-1")
	store.Create(&domain.DatabaseInstance{ProjectID: "existing-target", OrgID: "org", Status: "ACTIVE"})
	adapter.SetInstanceStore(store)

	_, err := adapter.Restore(context.Background(), inst, domain.RestoreRequest{
		NewProjectName: "existing-target", TargetProjectID: "existing-target",
	})
	if err == nil {
		t.Fatal("expected error for colliding new project id")
	}
	if !errors.Is(err, ErrProjectIDTaken) {
		t.Errorf("err: got %v, want ErrProjectIDTaken", err)
	}
}

func mapKeys(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// The restored container's superuser keeps this password, so it must not be
// derivable from when the restore ran.
func TestRestoredDockerSuperuserPasswordIsRandom(t *testing.T) {
	first, second := generateRestorePassword(), generateRestorePassword()
	if first == second {
		t.Fatal("two restores were given the same superuser password")
	}
	for _, password := range []string{first, second} {
		if len(password) < 32 {
			t.Errorf("restore password is %d chars, want at least 32", len(password))
		}
		if strings.HasPrefix(password, "restored-") {
			t.Errorf("restore password is predictable: %s", password)
		}
	}
}

// A restored project runs at its plan's size, exactly like a new one (EXC-573).
func TestDockerAdapter_Restore_SizesTheContainerByThePlan(t *testing.T) {
	adapter, store, _, uploader, records := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	dc := &fakeDockerClientForAdapter{}
	adapter.SetDockerClient(dc)
	adapter.SetProjectRegistrar(&fakeRegistrar{store: store})
	src, _ := store.FindByProjectID("dk-1")
	uploader.objects["test-backups/backups/dk-1/manual/b1.tar.gz"] = minimalGzippedTar(t)
	records.Save(context.Background(), &domain.BackupRecord{ID: "b1", ProjectID: "dk-1", Status: "COMPLETED", Type: "MANUAL",
		Timestamp: time.Now().UTC().Format(time.RFC3339)})

	if _, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dk-sized", TargetProjectID: "dk-sized"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	want := provisioner.ContainerLimits{MemoryBytes: 16 << 30, NanoCPUs: 4_000_000_000}
	if dc.limits != want {
		t.Fatalf("restored container limits = %+v, want %+v", dc.limits, want)
	}
}

// No plan, no size: the restore is refused before anything is created.
func TestDockerAdapter_Restore_RefusesWithoutAPlan(t *testing.T) {
	adapter, store, _, uploader, records := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	adapter.SetRestorePlanSource(nil)
	dc := &fakeDockerClientForAdapter{}
	adapter.SetDockerClient(dc)
	adapter.SetProjectRegistrar(&fakeRegistrar{store: store})
	src, _ := store.FindByProjectID("dk-1")
	uploader.objects["test-backups/backups/dk-1/manual/b1.tar.gz"] = minimalGzippedTar(t)
	records.Save(context.Background(), &domain.BackupRecord{ID: "b1", ProjectID: "dk-1", Status: "COMPLETED", Type: "MANUAL",
		Timestamp: time.Now().UTC().Format(time.RFC3339)})

	_, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dk-x", TargetProjectID: "dk-x"})
	if !errors.Is(err, ErrRestorePlanNotConfigured) {
		t.Fatalf("err = %v, want ErrRestorePlanNotConfigured", err)
	}
	if dc.createdName != "" {
		t.Fatalf("container %q created anyway", dc.createdName)
	}
}

// A restored copy keeps the source's owner login (EXC-604): registration
// resets that role's password, and the container's superuser stays unfiled.
func TestDockerAdapter_Restore_RegistersTheSourcesOwnerNotTheSuperuser(t *testing.T) {
	adapter, store, _, uploader, records := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	dc := &fakeDockerClientForAdapter{}
	adapter.SetDockerClient(dc)
	registrar := &fakeRegistrar{store: store}
	adapter.SetProjectRegistrar(registrar)
	src, _ := store.FindByProjectID("dk-1")
	src.Username = "shop_owner"
	uploader.objects["test-backups/backups/dk-1/manual/backup-2026.tar.gz"] = minimalGzippedTar(t)
	records.Save(context.Background(), &domain.BackupRecord{
		ID: "backup-2026", ProjectID: "dk-1", Status: "COMPLETED", Type: "MANUAL",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})

	if _, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dk-restored", TargetProjectID: "dk-restored"}); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if len(registrar.calls) != 1 {
		t.Fatalf("registered %d times", len(registrar.calls))
	}
	registered := registrar.calls[0]
	if registered.Username != "shop_owner" {
		t.Fatalf("registered login %q, want the source's owner", registered.Username)
	}
	if !registrar.opts[0].ResetAdminPassword || registered.Password == "" {
		t.Fatal("the owner's password must be reset to a new filed one")
	}
	if registered.Password == dc.createdEnv["POSTGRES_PASSWORD"] {
		t.Fatal("the owner's password must not be the container's superuser password")
	}
}

// A source with no usable owner on record is refused before any container
// exists: the copy would be registered with no login, or with the superuser.
func TestDockerAdapter_Restore_RefusesASourceWithoutAnOwner(t *testing.T) {
	for _, owner := range []string{"", "postgres", "excalibase_app"} {
		t.Run("owner "+owner, func(t *testing.T) { restoreRefusesOwner(t, owner) })
	}
}

func restoreRefusesOwner(t *testing.T, owner string) {
	adapter, store, _, uploader, records := setupDockerAdapter(t)
	adapter.SetInstanceStore(store)
	dc := &fakeDockerClientForAdapter{}
	adapter.SetDockerClient(dc)
	adapter.SetProjectRegistrar(&fakeRegistrar{store: store})
	src, _ := store.FindByProjectID("dk-1")
	src.Username = owner
	uploader.objects["test-backups/backups/dk-1/manual/backup-2026.tar.gz"] = minimalGzippedTar(t)
	records.Save(context.Background(), &domain.BackupRecord{
		ID: "backup-2026", ProjectID: "dk-1", Status: "COMPLETED", Type: "MANUAL",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
	})
	_, err := adapter.Restore(context.Background(), src, domain.RestoreRequest{NewProjectName: "dk-restored", TargetProjectID: "dk-restored"})
	if err == nil || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("a source without an owner was restored: %v", err)
	}
	if dc.createdName != "" {
		t.Fatal("a container was created before the refusal")
	}
}
