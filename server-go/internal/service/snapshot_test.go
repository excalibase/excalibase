package service

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	snapshotPodKey = "org-snap/snap-db-postgres-1"
	testSnapDB     = "snap-db"
	snapshotDump   = "PGDMP-binary-dump"
)

type fakeDumper struct {
	files map[string]string
	err   error
	calls int
}

func (f *fakeDumper) DumpDocuments(_ context.Context, _ string, sink docbrowser.FileWriter) error {
	f.calls++
	for name, content := range f.files {
		if err := sink.WriteFile(name, func(w io.Writer) error {
			_, err := io.WriteString(w, content)
			return err
		}); err != nil {
			return err
		}
	}
	return f.err
}

// snapshotFixture is a service over a project whose pg_dump prints snapshotDump.
func snapshotFixture(t *testing.T, documentDB bool, dumper DocumentDumper) (*SnapshotService, *k8s.MockClient) {
	t.Helper()
	store, _ := storage.NewFileSystemStore(t.TempDir())
	mock := k8s.NewMockClient()
	mock.ExecOutput[snapshotPodKey] = snapshotDump
	if err := store.Create(&domain.DatabaseInstance{
		ProjectID: testSnapDB, Namespace: "org-snap", Status: "ACTIVE",
		DatabaseName: "app", DocumentDB: documentDB,
	}); err != nil {
		t.Fatal(err)
	}
	svc := NewSnapshotService(store, mock)
	if dumper != nil {
		svc.SetDocumentDumper(dumper)
	}
	return svc, mock
}

// exportTo prepares and streams an export, returning what the client got.
func exportTo(t *testing.T, svc *SnapshotService, req domain.SnapshotExportRequest) (string, string, error) {
	t.Helper()
	export, err := svc.PrepareSnapshot(context.Background(), testSnapDB, req)
	if err != nil {
		return "", "", err
	}
	var out bytes.Buffer
	err = export.WriteTo(context.Background(), &out)
	return out.String(), export.Filename, err
}

func untar(t *testing.T, data string) map[string]string {
	t.Helper()
	files := map[string]string{}
	reader := tar.NewReader(strings.NewReader(data))
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return files
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		files[header.Name] = string(content)
	}
}

// EXC-906: the dump goes to the client; nothing is kept on this replica.
func TestAnExportStreamsTheDumpAndKeepsNothingOnDisk(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	svc, _ := snapshotFixture(t, false, nil)

	dump, filename, err := exportTo(t, svc, domain.SnapshotExportRequest{Format: "plain"})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if dump != snapshotDump {
		t.Errorf("dump = %q", dump)
	}
	if !strings.HasPrefix(filename, testSnapDB+"-") || !strings.HasSuffix(filename, ".sql") {
		t.Errorf("filename = %q", filename)
	}
	assertEmptyDir(t, tmp)
}

func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("%d files left behind in %s", len(entries), dir)
	}
}

func TestACustomFormatExportIsNamedDump(t *testing.T) {
	svc, _ := snapshotFixture(t, false, nil)
	_, filename, err := exportTo(t, svc, domain.SnapshotExportRequest{})
	if err != nil || !strings.HasSuffix(filename, ".dump") {
		t.Fatalf("filename %q err %v", filename, err)
	}
}

// Each chunk reaches the client as it is produced: the service never holds
// the whole dump.
type chunkingClient struct {
	*k8s.MockClient
	chunks int
	size   int
}

func (c *chunkingClient) StreamExecInPod(_ context.Context, _, _, _ string, _ []string, _ io.Reader, out io.Writer) error {
	chunk := bytes.Repeat([]byte("x"), c.size)
	for range c.chunks {
		if _, err := out.Write(chunk); err != nil {
			return err
		}
	}
	return nil
}

type countingWriter struct{ writes, bytes, largest int }

func (c *countingWriter) Write(p []byte) (int, error) {
	c.writes++
	c.bytes += len(p)
	c.largest = max(c.largest, len(p))
	return len(p), nil
}

func TestAnExportPassesEachChunkOnWithoutBufferingTheDump(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	_ = store.Create(&domain.DatabaseInstance{ProjectID: testSnapDB, Namespace: "org-snap", Status: "ACTIVE", DatabaseName: "app"})
	svc := NewSnapshotService(store, &chunkingClient{MockClient: k8s.NewMockClient(), chunks: 64, size: 1 << 20})
	export, err := svc.PrepareSnapshot(context.Background(), testSnapDB, domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatal(err)
	}
	sink := &countingWriter{}
	if err := export.WriteTo(context.Background(), sink); err != nil {
		t.Fatal(err)
	}
	// The pieces may be cut smaller on the way, never gathered into larger ones.
	if sink.writes < 64 || sink.largest > 1<<20 || sink.bytes != 64<<20 {
		t.Fatalf("writes=%d largest=%d bytes=%d", sink.writes, sink.largest, sink.bytes)
	}
}

func TestAnExportOfAnotherPathIsRefused(t *testing.T) {
	svc, _ := snapshotFixture(t, false, nil)
	if _, err := svc.PrepareSnapshot(context.Background(), "../../etc", domain.SnapshotExportRequest{}); err == nil {
		t.Error("an escaping project id must be refused")
	}
	if _, err := svc.PrepareSnapshot(context.Background(), "no-such-project", domain.SnapshotExportRequest{}); err == nil {
		t.Error("an unknown project must be refused")
	}
}

// A store that answers for any id: only the service's own check stands
// between an odd id and the filename the client is sent.
type anyProjectStore struct{ storage.InstanceStore }

func (anyProjectStore) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	return &domain.DatabaseInstance{ProjectID: id, Namespace: "ns", DatabaseName: "app"}, nil
}

func TestAProjectIdThatIsNotAPathComponentNeverNamesTheDownload(t *testing.T) {
	svc := NewSnapshotService(anyProjectStore{}, k8s.NewMockClient())
	for _, id := range []string{"../../etc", "a/b", "x\r\nSet-Cookie: a=b"} {
		if _, err := svc.PrepareSnapshot(context.Background(), id, domain.SnapshotExportRequest{}); err == nil {
			t.Errorf("project id %q was accepted", id)
		}
	}
}

func TestAFailedDumpIsAnError(t *testing.T) {
	svc, mock := snapshotFixture(t, false, nil)
	mock.ExecError[snapshotPodKey] = errors.New("pod gone")
	if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{}); err == nil {
		t.Fatal("a failed pg_dump must fail the export")
	}
}

func TestADocumentDBExportBundlesTheDatabaseDumpAndEveryCollection(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	dumper := &fakeDumper{files: map[string]string{
		"shop/orders.bson": "BSON", "shop/orders.metadata.json": `{"collectionName":"orders"}`,
	}}
	svc, _ := snapshotFixture(t, true, dumper)

	data, filename, err := exportTo(t, svc, domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if !strings.HasSuffix(filename, ".tar") {
		t.Fatalf("filename %q", filename)
	}
	files := untar(t, data)
	want := map[string]string{
		"app.dump": snapshotDump, "mongo/shop/orders.bson": "BSON",
		"mongo/shop/orders.metadata.json": `{"collectionName":"orders"}`,
	}
	for name, content := range want {
		if files[name] != content {
			t.Errorf("%s = %q, want %q (files: %v)", name, files[name], content, files)
		}
	}
	assertEmptyDir(t, tmp)
}

func TestADocumentDBExportIsRefusedWithoutADocumentDumper(t *testing.T) {
	svc, _ := snapshotFixture(t, true, nil)
	if _, err := svc.PrepareSnapshot(context.Background(), testSnapDB, domain.SnapshotExportRequest{}); !errors.Is(err, ErrDocumentExportUnavailable) {
		t.Fatal("an export that would leave the documents out must fail")
	}
}

func TestADocumentDBExportFailsAndCleansUpWhenTheDocumentsCannotBeRead(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	svc, _ := snapshotFixture(t, true, &fakeDumper{err: errors.New("gateway down")})
	if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{}); err == nil {
		t.Fatal("a failed document dump must fail the export")
	}
	assertEmptyDir(t, tmp)
}

func TestADocumentDBExportFailsAndCleansUpWhenTheDatabaseDumpFails(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	svc, mock := snapshotFixture(t, true, &fakeDumper{})
	mock.ExecError[snapshotPodKey] = errors.New("pod gone")
	if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{}); err == nil {
		t.Fatal("a failed pg_dump must fail the bundle")
	}
	assertEmptyDir(t, tmp)
}

type halfWrittenDumper struct{}

func (halfWrittenDumper) DumpDocuments(_ context.Context, _ string, sink docbrowser.FileWriter) error {
	return sink.WriteFile("shop/orders.bson", func(w io.Writer) error {
		if _, err := io.WriteString(w, "partial"); err != nil {
			return err
		}
		return errors.New("cursor lost")
	})
}

func TestADocumentDBExportFailsAndCleansUpWhenACollectionFailsHalfWay(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	svc, _ := snapshotFixture(t, true, halfWrittenDumper{})
	if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{}); err == nil {
		t.Fatal("a half-written collection must fail the export")
	}
	assertEmptyDir(t, tmp)
}

func TestAPostgresExportNeverAsksForDocuments(t *testing.T) {
	dumper := &fakeDumper{}
	svc, _ := snapshotFixture(t, false, dumper)
	if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{}); err != nil {
		t.Fatalf("export: %v", err)
	}
	if dumper.calls != 0 {
		t.Fatalf("a Postgres project has no documents to dump (calls=%d)", dumper.calls)
	}
}

func TestADataOnlyExportDumpsDataAndBothOnlyChoicesAreRefused(t *testing.T) {
	svc, mock := snapshotFixture(t, false, nil)
	if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{DataOnly: true}); err != nil {
		t.Fatalf("export: %v", err)
	}
	if last := mock.ExecCommands[len(mock.ExecCommands)-1]; !strings.Contains(last, "--data-only") || !strings.Contains(last, "-d app") {
		t.Fatalf("pg_dump = %q", last)
	}
	for _, req := range []domain.SnapshotExportRequest{{DataOnly: true, SchemaOnly: true}, {Format: "directory"}} {
		if _, err := svc.PrepareSnapshot(context.Background(), testSnapDB, req); !errors.Is(err, ErrInvalidSnapshotRequest) {
			t.Fatalf("%+v: error = %v, want ErrInvalidSnapshotRequest", req, err)
		}
	}
}

func TestASnapshotServiceSaysWhetherItExportsDocuments(t *testing.T) {
	without, _ := snapshotFixture(t, true, nil)
	with, _ := snapshotFixture(t, true, &fakeDumper{})
	if without.ExportsDocuments() || !with.ExportsDocuments() {
		t.Fatal("ExportsDocuments must follow the wired dumper")
	}
}

func TestAnExportCanNameTablesToKeepAndToLeaveOut(t *testing.T) {
	svc, mock := snapshotFixture(t, false, nil)
	if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{
		SchemaOnly: true, Tables: []string{"orders"}, ExcludeTables: []string{"audit"},
	}); err != nil {
		t.Fatalf("export: %v", err)
	}
	last := mock.ExecCommands[len(mock.ExecCommands)-1]
	for _, want := range []string{"--schema-only", "-t orders", "-T audit"} {
		if !strings.Contains(last, want) {
			t.Errorf("pg_dump = %q, missing %q", last, want)
		}
	}
}

func TestAnExportWithoutADatabaseNameIsRefused(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	if err := store.Create(&domain.DatabaseInstance{ProjectID: testSnapDB, Namespace: "org", Status: "ACTIVE"}); err != nil {
		t.Fatal(err)
	}
	svc := NewSnapshotService(store, k8s.NewMockClient())
	if _, err := svc.PrepareSnapshot(context.Background(), testSnapDB, domain.SnapshotExportRequest{}); err == nil {
		t.Fatal("an export must name the database it dumps, not guess one")
	}
}

// EXC-628: a snapshot is downloaded by project Admins, so it never carries the
// auth schema, whatever tables the request names.
func TestPgDumpCommand_LeavesOutTheAuthSchema(t *testing.T) {
	for _, req := range []domain.SnapshotExportRequest{
		{},
		{Tables: []string{"auth.users", "public.notes"}},
		{DataOnly: true},
	} {
		cmd := strings.Join(pgDumpCommand("app", "plain", req), " ")
		if !strings.Contains(cmd, "--exclude-schema=auth") || !strings.Contains(cmd, "--exclude-table=auth.*") {
			t.Errorf("pg_dump for %+v keeps the auth schema: %s", req, cmd)
		}
	}
}

// spoolSpy lists the spool directory while a collection is being written.
type spoolSpy struct {
	dir  string
	seen int
}

func (s *spoolSpy) DumpDocuments(_ context.Context, _ string, sink docbrowser.FileWriter) error {
	return sink.WriteFile("shop/orders.bson", func(w io.Writer) error {
		entries, err := os.ReadDir(s.dir)
		s.seen = len(entries)
		_, _ = io.WriteString(w, "BSON")
		return err
	})
}

func TestADocumentDBExportSpoolsInTheConfiguredDirectory(t *testing.T) {
	tmp, spool := t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	spy := &spoolSpy{dir: spool}
	svc, _ := snapshotFixture(t, true, spy)
	svc.SetSpool(spool, 0)

	if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{}); err != nil {
		t.Fatalf("export: %v", err)
	}
	if spy.seen != 1 {
		t.Errorf("spool held %d files while a collection was written, want 1", spy.seen)
	}
	assertEmptyDir(t, tmp)
	assertEmptyDir(t, spool)
}

func TestAFullSpoolFailsTheExportCleanly(t *testing.T) {
	spool := t.TempDir()
	svc, _ := snapshotFixture(t, true, &fakeDumper{})
	svc.SetSpool(spool, int64(len(snapshotDump)-1))

	_, _, err := exportTo(t, svc, domain.SnapshotExportRequest{})
	if !errors.Is(err, ErrSnapshotSpoolFull) {
		t.Fatalf("err = %v, want ErrSnapshotSpoolFull", err)
	}
	assertEmptyDir(t, spool)
}

func TestTheSpoolBudgetIsReleasedWhenAnExportEnds(t *testing.T) {
	spool := t.TempDir()
	svc, _ := snapshotFixture(t, true, &fakeDumper{})
	svc.SetSpool(spool, int64(len(snapshotDump)))
	for range 3 {
		if _, _, err := exportTo(t, svc, domain.SnapshotExportRequest{}); err != nil {
			t.Fatalf("export: %v", err)
		}
	}
}

// blockingClient holds a dump open until released.
type blockingClient struct {
	*k8s.MockClient
	started chan struct{}
	release chan struct{}
}

func (b *blockingClient) StreamExecInPod(ctx context.Context, _, _, _ string, _ []string, _ io.Reader, out io.Writer) error {
	b.started <- struct{}{}
	select {
	case <-b.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	_, err := io.WriteString(out, snapshotDump)
	return err
}

func TestASecondExportOfOneProjectIsRefusedWhileOneRuns(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	_ = store.Create(&domain.DatabaseInstance{ProjectID: testSnapDB, Namespace: "org-snap", Status: "ACTIVE", DatabaseName: "app"})
	client := &blockingClient{MockClient: k8s.NewMockClient(), started: make(chan struct{}, 2), release: make(chan struct{})}
	svc := NewSnapshotService(store, client)
	first, err := svc.PrepareSnapshot(context.Background(), testSnapDB, domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.PrepareSnapshot(context.Background(), testSnapDB, domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- first.WriteTo(context.Background(), io.Discard) }()
	<-client.started

	// A short deadline: without the lock the second dump would wait for the first.
	secondCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := second.WriteTo(secondCtx, io.Discard); !errors.Is(err, ErrExportInProgress) {
		t.Fatalf("second export err = %v, want ErrExportInProgress", err)
	}
	close(client.release)
	if err := <-done; err != nil {
		t.Fatalf("first export: %v", err)
	}
	if err := second.WriteTo(context.Background(), io.Discard); err != nil {
		t.Fatalf("export after the first finished: %v", err)
	}
}

// sharedLocks stands for the platform database every replica asks.
type sharedLocks struct {
	mu   sync.Mutex
	held map[string]bool
}

func (l *sharedLocks) TryLock(_ context.Context, key string) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.held[key] {
		return nil, false, nil
	}
	l.held[key] = true
	return func() { l.mu.Lock(); delete(l.held, key); l.mu.Unlock() }, true, nil
}

// EXC-916: two provisioning replicas are two processes, so the one-dump rule
// must live in what they share, not in either one's memory.
func TestTwoReplicasCannotDumpOneProjectAtOnce(t *testing.T) {
	locks := &sharedLocks{held: map[string]bool{}}
	client := &blockingClient{MockClient: k8s.NewMockClient(), started: make(chan struct{}, 2), release: make(chan struct{})}
	var exports [2]*SnapshotExport
	for replica := range exports {
		store, _ := storage.NewFileSystemStore(t.TempDir())
		_ = store.Create(&domain.DatabaseInstance{ProjectID: testSnapDB, Namespace: "org-snap", Status: "ACTIVE", DatabaseName: "app"})
		svc := NewSnapshotService(store, client)
		svc.SetExportLocker(locks)
		export, err := svc.PrepareSnapshot(context.Background(), testSnapDB, domain.SnapshotExportRequest{})
		if err != nil {
			t.Fatal(err)
		}
		exports[replica] = export
	}
	done := make(chan error, 1)
	go func() { done <- exports[0].WriteTo(context.Background(), io.Discard) }()
	<-client.started

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := exports[1].WriteTo(ctx, io.Discard); !errors.Is(err, ErrExportInProgress) {
		t.Fatalf("the other replica's export err = %v, want ErrExportInProgress", err)
	}
	close(client.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(locks.held) != 0 {
		t.Errorf("locks left held: %v", locks.held)
	}
}

func TestAStartupEmptiesWhatACrashLeftInTheSpool(t *testing.T) {
	spool := t.TempDir()
	stale := filepath.Join(spool, ".snapshot-123")
	if err := os.WriteFile(stale, []byte("half a collection"), 0o600); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(spool, "other.txt")
	if err := os.WriteFile(keep, []byte("not ours"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc, _ := snapshotFixture(t, true, &fakeDumper{})
	svc.SetSpool(spool, 1<<20)
	if err := svc.PurgeSpool(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the leftover spool file survived: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("a file that is not a spool file was removed: %v", err)
	}
}

func TestPurgingAMissingSpoolIsNotAnError(t *testing.T) {
	svc, _ := snapshotFixture(t, true, &fakeDumper{})
	svc.SetSpool(filepath.Join(t.TempDir(), "never-made"), 1<<20)
	if err := svc.PurgeSpool(); err != nil {
		t.Fatal(err)
	}
}

// Each export holds one connection of the lock pool for its whole run, so the
// number running at once is capped below that pool's size.
func TestExportsOverTheCapAreRefusedWithTooManyExports(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	for _, project := range []string{"proj-a", "proj-b"} {
		_ = store.Create(&domain.DatabaseInstance{ProjectID: project, Namespace: "ns-" + project, Status: "ACTIVE", DatabaseName: "app"})
	}
	client := &blockingClient{MockClient: k8s.NewMockClient(), started: make(chan struct{}, 2), release: make(chan struct{})}
	svc := NewSnapshotService(store, client)
	svc.SetMaxConcurrentExports(1)
	first, err := svc.PrepareSnapshot(context.Background(), "proj-a", domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.PrepareSnapshot(context.Background(), "proj-b", domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- first.WriteTo(context.Background(), io.Discard) }()
	<-client.started

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := second.WriteTo(ctx, io.Discard); !errors.Is(err, ErrTooManyExports) {
		t.Fatalf("export over the cap err = %v, want ErrTooManyExports", err)
	}
	close(client.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := second.WriteTo(context.Background(), io.Discard); err != nil {
		t.Fatalf("export after a slot freed: %v", err)
	}
}

// EXC-1334: the platform's own schemas are not the customer's to load again.
func TestSnapshotDumpLeavesThePlatformSchemasOut(t *testing.T) {
	got := strings.Join(pgDumpCommand("app", "custom", domain.SnapshotExportRequest{}), " ")
	for _, want := range []string{
		"--exclude-schema=excalibase ", "--exclude-table=excalibase.*", "--exclude-schema=excalibase_cdc", "--exclude-table=excalibase_cdc.*",
		"--exclude-schema=excalibase_claim", "--exclude-table=excalibase_claim.*",
	} {
		if !strings.Contains(got+" ", want) {
			t.Errorf("%q lacks %q", got, want)
		}
	}
}

type panickingDumpClient struct{ *k8s.MockClient }

func (panickingDumpClient) StreamExecInPod(context.Context, string, string, string, []string, io.Reader, io.Writer) error {
	panic("no client")
}

// A single host has no Kubernetes client, and the export panics there. It must
// do so on the request's goroutine, where the server recovers it: on one of its
// own it would end the process.
func TestAnExportThatPanicsDoesSoOnTheCallersGoroutine(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	_ = store.Create(&domain.DatabaseInstance{ProjectID: testSnapDB, Namespace: "org-snap", Status: "ACTIVE", DatabaseName: "app"})
	export, err := NewSnapshotService(store, panickingDumpClient{k8s.NewMockClient()}).
		PrepareSnapshot(context.Background(), testSnapDB, domain.SnapshotExportRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("the panic did not reach the caller")
		}
	}()
	_ = export.WriteTo(context.Background(), io.Discard)
}
