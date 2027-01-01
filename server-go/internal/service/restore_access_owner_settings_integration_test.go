//go:build integration

package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1451 on real servers: settings a database's owner attached to it and to itself do not stop the step that
// revokes the old API keys again, in a restore or in putting the old data back.

const (
	settingsOwner    = "shop_owner"
	settingsProject  = "proj-a"
	settingsPassword = "shop-owner-pw"
	// keysInDatabase is enough for a limit of 1 ms to end the revokes every time. All but the last are revoked.
	keysInDatabase  = 5000
	highestKeySeen  = 6000
	restoredDataSQL = `TRUNCATE auth.api_keys, auth.refresh_tokens RESTART IDENTITY;
INSERT INTO auth.api_keys (key_hash, key_prefix, key_type, created_at)
	SELECT encode(sha256(n::text::bytea), 'hex'), 'esk', 'secret', now() - interval '2 hours' FROM generate_series(1, 5000) n;
INSERT INTO auth.refresh_tokens (token_hash, family_id, user_id, expiry_date)
	SELECT encode(sha256(n::text::bytea), 'hex'), gen_random_uuid(), 1, now() + interval '1 day' FROM generate_series(1, 5000) n;`
)

func TestOwnersSettingsDoNotStopTheRevokes_Postgres16(t *testing.T) {
	ownersSettingsSuite(t, testimages.Postgres16Alpine, false)
}

func TestOwnersSettingsDoNotStopTheRevokes_Postgres17(t *testing.T) {
	ownersSettingsSuite(t, testimages.Postgres17Alpine, true)
}

func TestOwnersSettingsDoNotStopTheRevokes_Postgres18(t *testing.T) {
	ownersSettingsSuite(t, testimages.Postgres18, true)
}

// countingDocker counts the access batches sent to the database.
type countingDocker struct {
	provisioner.DockerClient
	batches int
	// unasked fails the version question.
	unasked error
}

func (d *countingDocker) ExecInContainerStdin(ctx context.Context, container string, cmd []string, stdin string) (string, error) {
	if strings.Contains(stdin, postgresAccessSessionSQL) {
		d.batches++
	}
	if d.unasked != nil && isProbe(cmd) {
		return "", d.unasked
	}
	return d.DockerClient.ExecInContainerStdin(ctx, container, cmd, stdin)
}

type ownersSettings struct {
	docker *countingDocker
	svc    *ProvisioningService
	inst   *domain.DatabaseInstance
	record *fakeRevocations
	// admin and owner are single connections opened before any setting, so none reaches them.
	admin, owner, locker *sql.DB
	// heldFor is how long another session holds the key table locked once the data is loaded.
	heldFor time.Duration
}

// reloading is a cluster whose replaced database holds the data as it was before the revokes.
type reloading struct {
	*inPlaceWorld
	reload func()
}

func (r *reloading) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	r.reload()
	return r.inPlaceWorld.ReplaceDatabase(ctx, inst, target)
}

// failingOnce fails the first replaced database for a reason of its own, which puts the old data back.
type failingOnce struct {
	*realAccess
	failed bool
}

func (f *failingOnce) ReapplyAccess(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !f.failed {
		f.failed = true
		return errors.New("down")
	}
	return f.realAccess.ReapplyAccess(ctx, inst)
}

func startOwnersSettings(t *testing.T, image string) *ownersSettings {
	t.Helper()
	pg := startRolePostgresImage(t, image)
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	o := &ownersSettings{docker: &countingDocker{DockerClient: docker}, record: &fakeRevocations{highest: highestKeySeen}}
	o.inst = &domain.DatabaseInstance{ProjectID: settingsProject, DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker,
		Namespace: pg.container.GetContainerID(), DatabaseName: "app"}
	o.svc = NewProvisioningService(nil, nil, nil)
	o.svc.SetDockerClient(o.docker)
	o.svc.SetKeyRevocations(o.record)
	o.admin = oneConnection(t, pg.connect(t, "postgres", "p"))
	o.locker = oneConnection(t, pg.connect(t, "postgres", "p"))
	mustExec(t, o.admin, sourceEndUserAuthSQL)
	mustExec(t, o.admin, "CREATE ROLE "+settingsOwner+" LOGIN PASSWORD '"+settingsPassword+"'")
	mustExec(t, o.admin, "ALTER DATABASE app OWNER TO "+settingsOwner)
	o.owner = oneConnection(t, pg.connect(t, settingsOwner, settingsPassword))
	for id := int64(1); id < keysInDatabase; id++ {
		o.record.rows = append(o.record.rows, domain.RevokedAPIKey{ProjectID: settingsProject, KeyID: id, RevokedAt: time.Now().UTC().Add(-time.Hour)})
	}
	return o
}

func oneConnection(t *testing.T, db *sql.DB) *sql.DB {
	t.Helper()
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		t.Fatal(err)
	}
	return db
}

func ownersSettingsSuite(t *testing.T, image string, hasTransactionTimeout bool) {
	o := startOwnersSettings(t, image)
	settings := map[string][]string{
		"none":                    nil,
		"statement_timeout":       {"statement_timeout = '1ms'"},
		"role":                    {"role = '" + settingsOwner + "'"},
		"local_preload_libraries": {"local_preload_libraries = 'no_such_library'"},
	}
	if hasTransactionTimeout {
		settings["transaction_timeout"] = []string{"transaction_timeout = '1ms'"}
	} else if _, err := o.owner.Exec("ALTER DATABASE app SET transaction_timeout = '1ms'"); err == nil {
		t.Fatal("this server has a transaction_timeout")
	}
	var all []string
	for _, one := range settings {
		all = append(all, one...)
	}
	settings["all"] = all
	for name, set := range settings {
		t.Run(name, func(t *testing.T) {
			o.ownerSets(t, set)
			t.Run("restore", o.restore)
			t.Run("old data put back", o.putBack)
			t.Run("sign-ins alone", o.signInsAlone)
			if name == "none" || name == "all" {
				t.Run("a lock held for a while", o.lockHeldForAWhile)
			}
		})
	}
	o.ownerSets(t, all)
	t.Run("another reason stays closed", o.anotherReasonStaysClosed)
	if hasTransactionTimeout {
		t.Run("version not answered stays closed", o.versionNotAnsweredStaysClosed)
	}
	// Last: it cuts the connections of the cases above.
	t.Run("the server stops right after", o.serverStopsRightAfter)
}

// ownerSets attaches the settings to the database and to the owner's own role, as the owner.
func (o *ownersSettings) ownerSets(t *testing.T, settings []string) {
	t.Helper()
	mustExec(t, o.admin, "ALTER DATABASE app RESET ALL")
	mustExec(t, o.admin, "ALTER ROLE "+settingsOwner+" RESET ALL")
	for _, setting := range settings {
		mustExec(t, o.owner, "ALTER DATABASE app SET "+setting)
		mustExec(t, o.owner, "ALTER ROLE "+settingsOwner+" SET "+setting)
	}
}

func (o *ownersSettings) count(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := o.admin.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// begin forgets the last case and answers the restore's two sides.
func (o *ownersSettings) begin(t *testing.T) (*inPlaceWorld, *InPlaceRestore, *reloading, *realAccess) {
	t.Helper()
	o.docker.batches, o.record.recorded, o.record.refusedTo = 0, nil, nil
	world, restorer := newInPlaceWorld(t, inPlaceProject())
	access := &realAccess{inPlaceWorld: world, svc: o.svc, inst: o.inst}
	restorer.projects = access
	return world, restorer, &reloading{inPlaceWorld: world, reload: func() {
		mustExec(t, o.admin, restoredDataSQL)
		o.holdLock(t)
	}}, access
}

func projectStatus(t *testing.T, world *inPlaceWorld) string {
	t.Helper()
	row, err := world.instances.FindByProjectID(settingsProject)
	if err != nil {
		t.Fatal(err)
	}
	return row.Status
}

func (o *ownersSettings) restore(t *testing.T) {
	world, restorer, cluster, _ := o.begin(t)
	issued := time.Now().UTC()
	if err := restorer.Restore(context.Background(), cluster, settingsProject, restoreAt()); err != nil {
		t.Errorf("Restore: %v", err)
	}
	if status := projectStatus(t, world); status != string(domain.StatusActive) {
		t.Fatalf("the project is %s", status)
	}
	o.assertRevoked(t, issued)
	if left := o.count(t, "SELECT count(*) FROM auth.refresh_tokens"); left != 0 {
		t.Errorf("%d sign-ins came back", left)
	}
	if o.docker.batches != 2 {
		t.Errorf("%d batches, want the revokes once and the sign-ins once", o.docker.batches)
	}
}

func (o *ownersSettings) putBack(t *testing.T) {
	world, restorer, cluster, access := o.begin(t)
	restorer.projects = &failingOnce{realAccess: access}
	issued := time.Now().UTC()
	if err := restorer.Restore(context.Background(), cluster, settingsProject, restoreAt()); err == nil {
		t.Error("a restore that was put back reported success")
	}
	if status := projectStatus(t, world); status != string(domain.StatusActive) || len(world.targets) != 2 {
		t.Fatalf("the project is %s after %d replacements", status, len(world.targets))
	}
	o.assertRevoked(t, issued)
	if o.docker.batches != 1 {
		t.Errorf("the revokes were sent %d times", o.docker.batches)
	}
}

// assertRevoked: only the key that was never revoked is live, and a token made at issued from any other is refused,
// which is one made no later than the time its key's tokens are refused to.
func (o *ownersSettings) assertRevoked(t *testing.T, issued time.Time) {
	t.Helper()
	if live := o.count(t, "SELECT count(*) FROM auth.api_keys WHERE revoked_at IS NULL"); live != 1 {
		t.Errorf("%d keys are live, want 1", live)
	}
	if last := o.count(t, fmt.Sprintf("SELECT count(*) FROM auth.api_keys WHERE id = %d AND revoked_at IS NULL", keysInDatabase)); last != 1 {
		t.Error("the key that was never revoked is not live")
	}
	if next := o.count(t, "SELECT last_value FROM auth.api_keys_id_seq"); next != highestKeySeen {
		t.Errorf("the key counter stands at %d", next)
	}
	refused := map[int64]bool{}
	for i, row := range o.record.recorded {
		refused[row.KeyID] = !issued.After(o.record.refusedTo[i])
	}
	for _, row := range o.record.rows {
		if !refused[row.KeyID] {
			t.Fatalf("a token made from revoked key %d is still taken", row.KeyID)
		}
	}
	if len(refused) != len(o.record.rows) {
		t.Errorf("the tokens of %d keys are refused, want %d", len(refused), len(o.record.rows))
	}
}

func (o *ownersSettings) signInsAlone(t *testing.T) {
	mustExec(t, o.admin, restoredDataSQL)
	if err := o.svc.EndAppSignIns(context.Background(), o.inst); err != nil {
		t.Errorf("EndAppSignIns: %v", err)
	}
	if left := o.count(t, "SELECT count(*) FROM auth.refresh_tokens"); left != 0 {
		t.Errorf("%d sign-ins are left", left)
	}
}

// The batch fails half way, after the revokes, both in the restore and on the way back. The project stays closed,
// and once the reason is gone the next restore opens it.
func (o *ownersSettings) anotherReasonStaysClosed(t *testing.T) {
	world, restorer, cluster, _ := o.begin(t)
	mustExec(t, o.admin, "ALTER SEQUENCE auth.api_keys_id_seq RENAME TO aside")
	err := restorer.Restore(context.Background(), cluster, settingsProject, restoreAt())
	if err == nil || projectStatus(t, world) != string(domain.StatusRestoring) || hasEntry(world.calls, "announce") {
		t.Fatalf("err %v, status %s, calls %v", err, projectStatus(t, world), world.calls)
	}
	if o.docker.batches != 2 {
		t.Errorf("%d batches for two databases", o.docker.batches)
	}
	mustExec(t, o.admin, "ALTER SEQUENCE auth.aside RENAME TO api_keys_id_seq")
	issued := time.Now().UTC()
	if err := restorer.Restore(context.Background(), cluster, settingsProject, restoreAt()); err != nil {
		t.Fatalf("the next restore: %v", err)
	}
	if status := projectStatus(t, world); status != string(domain.StatusActive) {
		t.Fatalf("after the next restore the project is %s", status)
	}
	o.assertRevoked(t, issued)
}

// lockHeldForAWhile: the step waits for a lock that is released, in the restore and on the way back.
func (o *ownersSettings) lockHeldForAWhile(t *testing.T) {
	o.heldFor = 5 * time.Second
	defer func() { o.heldFor = 0 }()
	for name, run := range map[string]func(*testing.T){"restore": o.restore, "old data put back": o.putBack} {
		t.Run(name, func(t *testing.T) {
			began := time.Now()
			run(t)
			if took := time.Since(began); took < o.heldFor {
				t.Errorf("done after %s, so nothing waited for the lock", took)
			}
		})
	}
}

// holdLock locks the key table against writes, and returns while the lock is held.
func (o *ownersSettings) holdLock(t *testing.T) {
	t.Helper()
	if o.heldFor == 0 {
		return
	}
	tx, err := o.locker.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("LOCK TABLE auth.api_keys IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(o.heldFor, func() { _ = tx.Rollback() })
}

// The limit then stands and ends the batch, in the restore and on the way back: the project stays closed.
func (o *ownersSettings) versionNotAnsweredStaysClosed(t *testing.T) {
	o.ownerSets(t, []string{"transaction_timeout = '1ms'"})
	world, restorer, cluster, _ := o.begin(t)
	o.docker.unasked = errors.New("exec refused")
	defer func() { o.docker.unasked = nil }()
	err := restorer.Restore(context.Background(), cluster, settingsProject, restoreAt())
	if err == nil || projectStatus(t, world) != string(domain.StatusRestoring) || hasEntry(world.calls, "announce") {
		t.Fatalf("err %v, status %s, calls %v", err, projectStatus(t, world), world.calls)
	}
	if o.docker.batches != 2 {
		t.Errorf("%d batches for two databases", o.docker.batches)
	}
}

// serverStopsRightAfter: what a step answered as done is still done when the server dies at once and comes back.
func (o *ownersSettings) serverStopsRightAfter(t *testing.T) {
	o.ownerSets(t, []string{"synchronous_commit = off"})
	// The server writes late by itself as seldom as it can, so only what the step waited for is on disk.
	mustExec(t, o.admin, "ALTER SYSTEM SET wal_writer_delay = '10s'")
	mustExec(t, o.admin, "ALTER SYSTEM SET wal_writer_flush_after = '1GB'")
	o.dieAndComeBack(t)
	for name, step := range map[string]struct {
		run  func(context.Context, *domain.DatabaseInstance) error
		left string
		want string
	}{
		"revokes":  {o.svc.reapplyKeyRevokes, "SELECT count(*) FROM auth.api_keys WHERE revoked_at IS NULL", "1"},
		"sign-ins": {o.svc.EndAppSignIns, "SELECT count(*) FROM auth.refresh_tokens", "0"},
	} {
		t.Run(name, func(t *testing.T) {
			o.ask(t, restoredDataSQL)
			o.ask(t, "CHECKPOINT")
			if err := step.run(t.Context(), o.inst); err != nil {
				t.Fatal(err)
			}
			o.dieAndComeBack(t)
			if left := o.ask(t, step.left); left != step.want {
				t.Errorf("%s left after the server came back, want %s", left, step.want)
			}
		})
	}
}

// ask runs a statement inside the container: a restarted one answers on another port.
func (o *ownersSettings) ask(t *testing.T, statement string) string {
	t.Helper()
	out, err := dockerExecPSQLQuery(t.Context(), o.inst.Namespace, "p", statement)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(out)
}

// dieAndComeBack kills the server with no chance to write anything, and starts it again.
func (o *ownersSettings) dieAndComeBack(t *testing.T) {
	t.Helper()
	for _, verb := range []string{"kill", "start"} {
		if out, err := exec.CommandContext(t.Context(), "docker", verb, o.inst.Namespace).CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %v: %s", verb, err, out)
		}
	}
	deadline := time.Now().Add(time.Minute)
	for {
		_, err := dockerExecPSQLQuery(t.Context(), o.inst.Namespace, "p", "SELECT 1")
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the server did not come back: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
