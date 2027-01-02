//go:build integration

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/volume"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// keptLab is a single host with the real provisioning service, the real writer of kept backups and the real restorer
// on real databases. Only the object store, the vault and the platform's rows are in memory.
type keptLab struct {
	svc       *ProvisioningService
	docker    *provisioner.RealDockerClient
	container string
	records   *fakeHeldRecords
	uploader  *fakeUploader
	object    *keptObject
	restorer  *HeldBackupRestorer
	backup    storage.RetainedServiceBackup
	audit     *auditRows
	builds    sync.WaitGroup
}

// noSchedules is a scheduler that accepts every schedule and runs none.
type noSchedules struct{}

func (noSchedules) Register(context.Context, *domain.BackupSchedule) error { return nil }
func (noSchedules) Unregister(context.Context, string) error               { return nil }

// keptObject serves the kept file; cut > 0 breaks the stream after that many bytes.
type keptObject struct {
	restoreStore
	data []byte
	cut  int
}

func (o *keptObject) Download(context.Context, string, string) (io.ReadCloser, error) {
	if o.cut > 0 {
		return io.NopCloser(io.MultiReader(bytes.NewReader(o.data[:o.cut]), brokenReader{})), nil
	}
	return io.NopCloser(bytes.NewReader(o.data)), nil
}

func newKeptLab(t *testing.T, wrap func(*provisioner.RealDockerClient) provisioner.DockerClient) *keptLab {
	t.Helper()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatalf("no docker daemon available: %v", err)
	}
	var engine provisioner.DockerClient = docker
	if wrap != nil {
		engine = wrap(docker)
	}
	svc, _, _, container := containerService(t)
	svc.k8sClient = nil
	svc.SetDefaultDeploymentMode(domain.ModeDocker)
	svc.SetDockerClient(engine)
	svc.factory = provisioner.NewFactory(provisioner.NewDockerPostgreSQLProvisioner(engine), provisioner.NewDockerMySQLProvisioner(engine))
	setOrgTier(svc, "org1", domain.Standard)
	svc.SetBackupSchedules(noSchedules{})
	l := &keptLab{svc: svc, docker: docker, container: container, records: newFakeHeldRecords(), uploader: &fakeUploader{}, object: &keptObject{}, audit: &auditRows{}}
	svc.SetBackgroundRunner(func(build func()) {
		l.builds.Add(1)
		go func() { defer l.builds.Done(); build() }()
	})
	creds := StaticBackupStorage(&domain.S3Credentials{Bucket: "platform-backups"})
	streamer := NewContainerDumpStreamer(NewDockerStreamer(docker.RawClient()))
	writer := NewHeldBackupWriter(l.records, svc.containers, creds,
		func(context.Context, *domain.S3Credentials) (ObjectUploader, error) { return l.uploader, nil }, features.NewStatic())
	writer.SetDumpStreamer(domain.ModeDocker, streamer)
	svc.SetHeldBackupWriter(writer)
	l.restorer = NewHeldBackupRestorer(HeldBackupRestorerDeps{Backups: l, Containers: svc.containers, Databases: svc, Instances: svc.store, Storage: creds,
		Open: func(context.Context, *domain.S3Credentials) (HeldObjectStore, error) { return l.object, nil }, Audit: l.audit, LinkOrigin: heldTestOrigin})
	l.restorer.SetLoader(domain.ModeDocker, streamer)
	t.Cleanup(func() {
		l.builds.Wait()
		rows, _ := svc.store.FindAll()
		for _, row := range rows {
			unprotect(t, svc.store, row.ProjectID)
			_ = svc.DeprovisionWithOptions(context.Background(), row.ProjectID, DeprovisionOptions{DeleteBackups: DeleteBackupsOption(true)})
		}
	})
	return l
}

func (l *keptLab) GetRetainedServiceBackup(_ context.Context, orgID, id string) (*storage.RetainedServiceBackup, error) {
	if l.backup.ID != id || l.backup.OrgID != orgID {
		return nil, storage.ErrRetainedBackupNotFound
	}
	kept := l.backup
	return &kept, nil
}

// add builds a database of the customer and returns its row.
func (l *keptLab) add(t *testing.T, req domain.ProvisioningRequest) *domain.DatabaseInstance {
	t.Helper()
	resp, err := l.svc.AddContainerDatabase(context.Background(), l.container, testUser1, req)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	row := l.row(t, resp.ProjectID)
	if row == nil || row.Status != string(domain.StatusActive) {
		t.Fatalf("the database was not built: %s", l.failure(t))
	}
	return row
}

func (l *keptLab) row(t *testing.T, id string) *domain.DatabaseInstance {
	t.Helper()
	row, err := l.svc.store.FindByProjectID(id)
	if err != nil {
		t.Fatal(err)
	}
	if row != nil && row.Status == string(domain.StageFailed) {
		t.Fatalf("%s failed: %s", id, row.FailureReason)
	}
	return row
}

func (l *keptLab) run(t *testing.T, row *domain.DatabaseInstance, statements string) string {
	t.Helper()
	if row == nil {
		t.Fatalf("there is no database; the project says: %q", l.failure(t))
	}
	client := []string{"psql", "-X", "-qtA", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", row.DatabaseName, "-f", "-"}
	if engineOf(row) == domain.MySQL {
		client = append(mysqlRootBatch(), row.DatabaseName)
	}
	out, err := l.docker.ExecInContainerStdin(context.Background(), row.Namespace, client, statements)
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return strings.TrimSpace(out)
}

// remove deletes the database as its owner does, its backup kept.
func (l *keptLab) remove(t *testing.T, row *domain.DatabaseInstance) {
	t.Helper()
	unprotect(t, l.svc.store, row.ProjectID)
	if err := l.svc.DeprovisionWithOptions(context.Background(), row.ProjectID, DeprovisionOptions{DeleteBackups: DeleteBackupsOption(false)}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if left, _ := l.svc.store.FindByProjectID(row.ProjectID); left != nil {
		t.Fatalf("the old database is still there: %s", left.Status)
	}
	kept := slices.Collect(maps.Values(l.records.records))
	if len(kept) != 1 {
		t.Fatalf("%d backups were kept, want 1", len(kept))
	}
	record := kept[0]
	if record.status != serviceBackupCompleted {
		t.Fatalf("the backup was not kept: %s %s", record.status, record.reason)
	}
	l.object.data = l.uploader.body
	l.object.body = string(l.uploader.body)
	l.backup = storage.RetainedServiceBackup{ID: record.start.ID, ContainerID: record.start.ContainerID, OrgID: "org1", ContainerName: "shop",
		Kind: record.start.Kind, ServiceID: record.start.ServiceID, Type: record.start.Type, Status: record.status, SizeBytes: record.size,
		Location: record.start.Location, RetainedUntil: time.Now().Add(7 * 24 * time.Hour)}
}

func (l *keptLab) restore(name string) (*HeldRestoreStarted, error) {
	return l.restorer.Restore(context.Background(), HeldRestoreRequest{OrgID: "org1", BackupID: l.backup.ID, ActorID: testUser1, DatabaseName: name})
}

func (l *keptLab) failure(t *testing.T) string {
	t.Helper()
	project, err := l.svc.containers.FindProject(context.Background(), l.container)
	if err != nil {
		t.Fatal(err)
	}
	return project.AddFailureReason
}

const keptPostgresSeed = `CREATE EXTENSION IF NOT EXISTS pgcrypto;
SET ROLE excalibase_app;
CREATE TYPE public.state AS ENUM ('new', 'paid');
CREATE TABLE public.customers (id bigint GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY, name text NOT NULL, extra jsonb);
CREATE TABLE public.orders (id serial PRIMARY KEY, customer bigint REFERENCES public.customers, state public.state, total numeric(10,2), made timestamptz);
INSERT INTO public.customers (name, extra) SELECT 'c' || g, jsonb_build_object('n', g) FROM generate_series(1, 500) g;
INSERT INTO public.orders (customer, state, total, made) SELECT 1 + g % 500, CASE WHEN g % 2 = 0 THEN 'paid' ELSE 'new' END::public.state, g / 7.0, timestamptz '2026-01-01' + g * interval '1 minute' FROM generate_series(1, 5000) g;
CREATE INDEX orders_made ON public.orders (made);
CREATE VIEW public.paid AS SELECT * FROM public.orders WHERE state = 'paid';
CREATE FUNCTION public.total_of(bigint) RETURNS numeric LANGUAGE sql AS $$ SELECT sum(total) FROM public.orders WHERE customer = $1 $$;
ALTER TABLE public.orders ENABLE ROW LEVEL SECURITY;
CREATE POLICY mine ON public.orders USING (customer = 1);
CREATE SCHEMA books; CREATE TABLE books.ledger (day date, sum int) PARTITION BY RANGE (day);
CREATE TABLE books.ledger_2026 PARTITION OF books.ledger FOR VALUES FROM ('2026-01-01') TO ('2027-01-01');
INSERT INTO books.ledger SELECT date '2026-01-01' + g, g FROM generate_series(0, 364) g;
`

const keptPostgresSum = `SELECT md5(string_agg(c::text, ',' ORDER BY id)) FROM public.customers c;
SELECT md5(string_agg(o::text, ',' ORDER BY id)) FROM public.orders o;
SELECT count(*), sum(sum) FROM books.ledger;
SELECT count(*) FROM public.paid; SELECT public.total_of(3);
SELECT count(*) FROM pg_policies WHERE tablename = 'orders'; SELECT count(*) FROM pg_indexes WHERE indexname = 'orders_made';
SELECT last_value FROM public.orders_id_seq; SELECT count(*) FROM pg_extension WHERE extname = 'pgcrypto';
SELECT tableowner FROM pg_tables WHERE tablename = 'orders';
`

const keptMySQLSum = `SELECT COUNT(*), MD5(GROUP_CONCAT(note ORDER BY id)) FROM kept;
SELECT COUNT(*) FROM information_schema.triggers WHERE trigger_schema = DATABASE();
SELECT COUNT(*) FROM information_schema.routines WHERE routine_schema = DATABASE();
`

// A database is made, filled and deleted by the real service, and its kept backup restored by it: the data is back.
func TestADeletedDatabaseComesBackWithItsData(t *testing.T) {
	postgres := func(major string) domain.ProvisioningRequest {
		return domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: major}
	}
	for _, c := range []struct {
		name      string
		req       domain.ProvisioningRequest
		seed, sum string
		version   string
	}{
		{"postgres-14", postgres("14"), keptPostgresSeed, keptPostgresSum, "SHOW server_version_num"},
		{"postgres-15", postgres("15"), keptPostgresSeed, keptPostgresSum, "SHOW server_version_num"},
		{"postgres-16", postgres("16"), keptPostgresSeed, keptPostgresSum, "SHOW server_version_num"},
		{"postgres-17", postgres("17"), keptPostgresSeed, keptPostgresSum, "SHOW server_version_num"},
		{"mysql", domain.ProvisioningRequest{DBType: domain.MySQL}, heldMySQLSeed, keptMySQLSum, "SELECT VERSION()"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l := newKeptLab(t, nil)
			old := l.add(t, c.req)
			l.run(t, old, c.seed)
			before, version := l.run(t, old, c.sum), l.run(t, old, c.version)
			l.remove(t, old)
			started, err := l.restore("back")
			if err != nil {
				t.Fatalf("the restore never starts; the customer reads: %v", err)
			}
			l.builds.Wait()
			row := l.row(t, started.DatabaseID)
			if row == nil || row.Status != string(domain.StatusActive) {
				t.Fatalf("no ACTIVE database at the end; the project says: %q", l.failure(t))
			}
			if got := l.run(t, row, c.sum); got != before {
				t.Fatalf("data after:\n%s\nbefore:\n%s", got, before)
			}
			if got := l.run(t, row, c.version); got != version {
				t.Errorf("came back on %s, was %s", got, version)
			}
			t.Logf("back on %s, %d bytes kept\n%s", version, len(l.object.data), before)
		})
	}
}

// The stream breaks halfway: the new database is removed, the backup stays, and the next try brings the data back.
func TestALoadThatDiesHalfwayCanBeTriedAgain(t *testing.T) {
	l := newKeptLab(t, nil)
	old := l.add(t, domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17"})
	l.run(t, old, keptPostgresSeed)
	before := l.run(t, old, keptPostgresSum)
	l.remove(t, old)
	l.object.cut = len(l.object.data) / 2
	first, err := l.restore("back")
	if err != nil {
		t.Fatal(err)
	}
	l.builds.Wait()
	l.goneWithItsContainer(t, first.DatabaseID)
	if got := l.failure(t); got != HeldRestoreFailedReason {
		t.Fatalf("it did not end in the load: %q", got)
	}
	l.object.cut = 0
	second, err := l.restore("back")
	if err != nil {
		t.Fatalf("the same name again: %v", err)
	}
	l.builds.Wait()
	if got := l.run(t, l.row(t, second.DatabaseID), keptPostgresSum); got != before {
		t.Fatalf("data after:\n%s\nbefore:\n%s", got, before)
	}
}

func (l *keptLab) goneWithItsContainer(t *testing.T, id string) {
	t.Helper()
	if row, _ := l.svc.store.FindByProjectID(id); row != nil {
		t.Fatalf("the half-loaded database is still there: %s", row.Status)
	}
	status, err := l.docker.ContainerStatus(context.Background(), provisioner.DatabaseContainerName(id))
	if err != nil || status != "not_found" {
		t.Fatalf("its container: %s %v", status, err)
	}
	if volumes, err := provisioner.ExistingDataVolumes(context.Background(), l.docker, id); err != nil || len(volumes) != 0 {
		t.Fatalf("its volumes: %v %v", volumes, err)
	}
}

// Two restores of one backup at the same moment: under two names both come back, under one name one is refused.
func TestTwoRestoresOfOneBackupAtOnce(t *testing.T) {
	l := newKeptLab(t, nil)
	old := l.add(t, domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17"})
	l.run(t, old, keptPostgresSeed)
	before := l.run(t, old, keptPostgresSum)
	l.remove(t, old)
	both := func(names ...string) (started []*HeldRestoreStarted, refused []error) {
		var wait sync.WaitGroup
		answers, errs := make([]*HeldRestoreStarted, 2), make([]error, 2)
		for i, name := range names {
			wait.Add(1)
			go func() { defer wait.Done(); answers[i], errs[i] = l.restore(name) }()
		}
		wait.Wait()
		for i := range names {
			if errs[i] != nil {
				refused = append(refused, errs[i])
			} else {
				started = append(started, answers[i])
			}
		}
		return started, refused
	}
	started, refused := both("one", "two")
	l.builds.Wait()
	if len(started) != 2 {
		t.Fatalf("refused: %v", refused)
	}
	for _, s := range started {
		if got := l.run(t, l.row(t, s.DatabaseID), keptPostgresSum); got != before {
			t.Fatalf("data after:\n%s\nbefore:\n%s", got, before)
		}
	}
}

// The platform's store keeps two databases of one name apart under its lock: of two restores under one name one is refused.
func TestTwoRestoresUnderOneNameMakeOneDatabase(t *testing.T) {
	pg := pgstore.New(t)
	svc, _ := containerServiceOn(t, pg)
	setOrgTier(svc, "org1", domain.Standard)
	container := pgContainer(t, pg, "org1").ID
	body := pgDumpHead(16, "17.12")
	r := &realRestore{svc: svc, object: &restoreStore{body: body}, loader: &restoreLoader{}, audit: &auditRows{}, org: "org1"}
	record := storage.RetainedServiceBackup{ID: restoreBackupID, ContainerID: container, OrgID: "org1", Kind: HeldBackupKindDatabase, ServiceID: "olddb",
		Type: HeldBackupTypePgDump, Status: serviceBackupCompleted, SizeBytes: int64(len(body)), RetainedUntil: time.Now().Add(48 * time.Hour),
		Location: "s3://platform-backups/database/" + container + "/olddb/hb-1.dump"}
	r.restorer = NewHeldBackupRestorer(HeldBackupRestorerDeps{Backups: restoreBackups{byID: map[string]storage.RetainedServiceBackup{record.ID: record}},
		Containers: pg, Databases: svc, Instances: pg, Storage: StaticBackupStorage(&domain.S3Credentials{Bucket: "platform-backups"}),
		Open: func(context.Context, *domain.S3Credentials) (HeldObjectStore, error) {
			return &keptObject{data: []byte(body), restoreStore: restoreStore{body: body}}, nil
		}})
	r.restorer.SetLoader(domain.ModeK8s, r.loader)
	var builds, wait sync.WaitGroup
	svc.SetBackgroundRunner(func(build func()) { builds.Add(1); go func() { defer builds.Done(); build() }() })
	errs := make([]error, 2)
	for i := range errs {
		wait.Add(1)
		go func() { defer wait.Done(); _, errs[i] = r.start("back") }()
	}
	wait.Wait()
	builds.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), ErrDatabaseNameTaken) {
		t.Fatalf("answers %v and %v, want one restore and one refusal by name", errs[0], errs[1])
	}
	if held, err := pg.DatabasesInProject(context.Background(), container); err != nil || held != 1 {
		t.Fatalf("the project holds %d databases (%v), want 1", held, err)
	}
}

// smallDisk gives every database made while bytes > 0 a data volume of that size, as a plan's disk is.
type smallDisk struct {
	*provisioner.RealDockerClient
	bytes int
}

func (d *smallDisk) CreateDataVolume(ctx context.Context, name, projectID string) error {
	if d.bytes == 0 {
		return d.RealDockerClient.CreateDataVolume(ctx, name, projectID)
	}
	return d.small(ctx, name, map[string]string{"excalibase.data": "database", "excalibase.managed": "true", "excalibase.project": projectID})
}

func (d *smallDisk) small(ctx context.Context, name string, labels map[string]string) error {
	_, err := d.RawClient().VolumeCreate(ctx, volume.CreateOptions{Name: name, Driver: "local", Labels: labels,
		DriverOpts: map[string]string{"type": "tmpfs", "device": "tmpfs", "o": fmt.Sprintf("size=%d", d.bytes)}})
	return err
}

func (d *smallDisk) CreateContainerSpec(ctx context.Context, spec provisioner.ContainerSpec) (string, error) {
	spec.Limits.MemoryBytes = 1536 << 20
	return d.RealDockerClient.CreateContainerSpec(ctx, spec)
}

// The file fits the new disk, its data does not: the new database goes, the backup stays and the customer reads why.
func TestDataLargerThanTheNewDiskEndsClearly(t *testing.T) {
	var disk *smallDisk
	l := newKeptLab(t, func(docker *provisioner.RealDockerClient) provisioner.DockerClient {
		disk = &smallDisk{RealDockerClient: docker}
		return disk
	})
	old := l.add(t, domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17"})
	l.run(t, old, "SET ROLE excalibase_app; CREATE TABLE public.big AS SELECT g AS id, repeat('a', 300) AS note FROM generate_series(1, 1500000) g")
	t.Logf("data %s", l.run(t, old, "SELECT pg_size_pretty(pg_database_size(current_database()))"))
	l.remove(t, old)
	t.Logf("kept file %d bytes", len(l.object.data))
	disk.bytes = 400 << 20
	started, err := l.restore("back")
	if err != nil {
		t.Fatal(err)
	}
	begun := time.Now()
	l.builds.Wait()
	t.Logf("ended after %s; the project says: %s", time.Since(begun).Round(time.Second), l.failure(t))
	l.goneWithItsContainer(t, started.DatabaseID)
	if got := l.failure(t); got != HeldRestoreNoSpaceReason {
		t.Errorf("the reason does not name the disk: %q", got)
	}
	disk.bytes = 0
	again, err := l.restore("back")
	if err != nil {
		t.Fatalf("the backup is no longer restorable: %v", err)
	}
	l.builds.Wait()
	if got := l.run(t, l.row(t, again.DatabaseID), "SELECT count(*) FROM public.big"); got != "1500000" {
		t.Fatalf("rows %s", got)
	}
}

// The rows fit the new disk, an index does not: Postgres gives the index's room back before the script looks.
func TestAnIndexLargerThanTheNewDiskNamesTheDisk(t *testing.T) {
	for _, mib := range []int{300, 340, 400} {
		t.Run(fmt.Sprintf("%d MiB", mib), func(t *testing.T) {
			var disk *smallDisk
			l := newKeptLab(t, func(docker *provisioner.RealDockerClient) provisioner.DockerClient {
				disk = &smallDisk{RealDockerClient: docker}
				return disk
			})
			old := l.add(t, domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "17"})
			l.run(t, old, "SET ROLE excalibase_app; CREATE TABLE public.big AS SELECT g AS id, repeat(md5(g::text), 3) AS note "+
				"FROM generate_series(1, 700000) g; CREATE INDEX big_note ON public.big (note, id)")
			l.remove(t, old)
			disk.bytes = mib << 20
			started, err := l.restore("back")
			if err != nil {
				t.Fatal(err)
			}
			l.builds.Wait()
			l.goneWithItsContainer(t, started.DatabaseID)
			if got := l.failure(t); got != HeldRestoreNoSpaceReason {
				t.Errorf("the reason does not name the disk: %q", got)
			}
		})
	}
}

// A head that does not say its version gives the newest, and a real dump of the oldest major loads into it.
func TestADumpOfTheOldestPostgresLoadsIntoTheNewest(t *testing.T) {
	l := newKeptLab(t, nil)
	old := l.add(t, domain.ProvisioningRequest{DBType: domain.PostgreSQL, PostgresVersion: "14"})
	l.run(t, old, keptPostgresSeed)
	before := l.run(t, old, keptPostgresSum)
	l.remove(t, old)
	l.object.data = bytes.Replace(l.object.data, []byte("14."), []byte("xx."), 2)
	l.object.body = string(l.object.data)
	started, err := l.restore("back")
	if err != nil {
		t.Fatal(err)
	}
	l.builds.Wait()
	row := l.row(t, started.DatabaseID)
	if got := l.run(t, row, keptPostgresSum); got != before {
		t.Fatalf("data after:\n%s\nbefore:\n%s", got, before)
	}
	if got := l.run(t, row, "SHOW server_version_num"); !strings.HasPrefix(got, "17") {
		t.Fatalf("loaded into %s", got)
	}
}
