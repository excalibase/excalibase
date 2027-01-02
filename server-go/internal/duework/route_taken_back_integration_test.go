//go:build integration

package duework_test

import (
	"context"
	"database/sql"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// project files a real row of a project, written by today's own code.
func (r *rig) project(p string, status domain.ProvisioningStage) {
	r.t.Helper()
	inst := &domain.DatabaseInstance{ProjectID: p, ProjectName: p, OrgID: "o", OwnerID: "u", DBType: domain.PostgreSQL, Namespace: "ns-" + p,
		Status: string(status), CurrentStage: status, DeploymentMode: domain.ModeK8s}
	if err := r.store.Create(inst); err != nil {
		r.t.Fatal(err)
	}
}

// today is the write of a server that knows no job: today's own UpdateIfStatus, the project's row and nothing else.
func (r *rig) today(p string, to domain.ProvisioningStage) {
	r.t.Helper()
	inst, err := r.store.FindByProjectID(p)
	if err != nil {
		r.t.Fatal(err)
	}
	from := inst.Status
	inst.Status, inst.CurrentStage = string(to), to
	if err := r.store.UpdateIfStatus(inst, from); err != nil {
		r.t.Fatal(err)
	}
}

// asked is a click of the new version: the job and the project's state in one transaction.
func (r *rig) asked(route, p string, state domain.ProvisioningStage) {
	r.t.Helper()
	err := r.tx(func(tx *sql.Tx) error {
		job := storage.RouteJob{ProjectID: p, OrgID: "o", Route: route, Steps: r.routes()[route].Names()}
		if started, err := postgres.StartRouteTx(context.Background(), tx, job, replacedBy(route)...); err != nil || !started {
			return err
		}
		if _, err := tx.Exec(`UPDATE database_instances SET status = $2 WHERE project_id = $1`, p, state); err != nil {
			return err
		}
		return setStatus(context.Background(), tx, p, "ASKED", "")
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

// The release is taken back (no down migration runs), the customer changes their mind on the version that knows no job, and
// the new version comes again. For every kind: what the customer has taken back is not done, forward or while it is undone.
func TestAJobNeverDoesWhatWasTakenBackOnTheOldVersion(t *testing.T) {
	const gone, paused, pausing, active = domain.StatusPendingDeletion, domain.StatusPaused, domain.StatusPausing, domain.StatusActive
	for name, c := range map[string]struct {
		route    string
		says     domain.ProvisioningStage
		meantime []domain.ProvisioningStage
		undoing  bool
		runs     bool
	}{
		"delete taken back":                       {route: "delete", says: gone, meantime: []domain.ProvisioningStage{paused}},
		"taken back and in use again":             {route: "delete", says: gone, meantime: []domain.ProvisioningStage{paused, active}},
		"taken back, then asked again":            {route: "delete", says: gone, meantime: []domain.ProvisioningStage{paused, gone}},
		"pause taken back":                        {route: "pause", says: pausing, meantime: []domain.ProvisioningStage{active}},
		"restore given up, database in use":       {route: "restore", says: domain.StatusRestoring, meantime: []domain.ProvisioningStage{active}},
		"given up, another restore asked":         {route: "restore", says: domain.StatusRestoring, meantime: []domain.ProvisioningStage{active, domain.StatusRestoring}},
		"create being undone, made again by hand": {route: "create", says: domain.StatusProvisioning, undoing: true, meantime: []domain.ProvisioningStage{domain.StageFailed, domain.StatusProvisioning, active}},
		"nobody touched it":                       {route: "delete", says: gone, runs: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.ready("p")
			r.project("p", active)
			r.asked(c.route, "p", c.says)
			if c.undoing {
				r.must(`UPDATE due_work SET undoing = true, done = steps`)
			}
			for _, state := range c.meantime {
				r.today("p", state)
			}
			before := r.things("p")
			start(t, r.dsn, "new-again")
			if c.runs {
				r.wait("p", "GONE")
				return
			}
			time.Sleep(2 * time.Second)
			if after := r.things("p"); after != before {
				t.Errorf("before %q, after the new version came back %q; job %q", before, after, r.row("p"))
			}
		})
	}
}

// The same at the last moment: the new server has begun and stands still, today's server takes the delete back, it wakes up.
func TestADeleteTakenBackWhileTheServerStandsStill(t *testing.T) {
	r := newRig(t)
	r.ready("p")
	r.project("p", domain.StatusActive)
	r.asked("delete", "p", domain.StatusPendingDeletion)
	s := start(t, r.dsn, "new", "SLOWSTEP=close", "SLOW=1s", "LEASE=1m", "NOLOCK=1") // the project's lease is lost with the outage
	for r.ask(`SELECT count(*) FROM calls WHERE step = 'close'`) == "0" {
		time.Sleep(20 * time.Millisecond)
	}
	s.signal(syscall.SIGSTOP)
	r.today("p", domain.StatusPaused)
	s.signal(syscall.SIGCONT)
	time.Sleep(3 * time.Second)
	if got := r.ask(`SELECT count(*) FROM calls WHERE step <> 'close'`); got != "0" {
		t.Errorf("%s more steps of a delete that was taken back; left: %s", got, r.things("p"))
	}
}

// A job writes the project's state itself, step by step: that is its own word and stops nothing.
func TestAJobsOwnStateIsItsOwnWord(t *testing.T) {
	r := newRig(t)
	r.project("p", domain.StatusProvisioning)
	r.asked("create", "p", domain.StatusProvisioning)
	r.must(`CREATE FUNCTION follow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		UPDATE database_instances SET status = NEW.status WHERE project_id = NEW.project; RETURN NEW; END $$`)
	r.must(`CREATE TRIGGER follow AFTER UPDATE ON status FOR EACH ROW EXECUTE FUNCTION follow()`)
	start(t, r.dsn, "new")
	r.wait("p", "READY")
	if got := r.ask(`SELECT status FROM database_instances WHERE project_id = 'p'`); got != "READY" {
		t.Errorf("the project says %q", got)
	}
}

// The real CancelDeletion with the real claimer on the real table, as a server without the kind has it, beside a delete on the
// queue. What the customer reads is what happens when the new version comes back; taken back, it can be asked again and runs.
func TestTheRealTakeBackBesideAJob(t *testing.T) {
	for name, c := range map[string]struct {
		sets  string
		older bool
		want  error
	}{
		"in the seven days":             {},
		"held by staff":                 {sets: `UPDATE due_work SET on_hold = true`},
		"our database is older":         {older: true, want: service.ErrPlatformDatabaseOlder},
		"after the step without return": {sets: `UPDATE database_instances SET status = 'DELETING'`, want: service.ErrNotScheduledForDeletion},
	} {
		t.Run(name, func(t *testing.T) {
			r := inTheSevenDays(t, c.sets)
			svc := service.NewProvisioningService(r.store, provisioner.NewFactory(), nil)
			svc.SetOrgStore(r.store)
			claimer := &service.OpenJobClaimer{Inner: service.NewAdvisoryOperationClaimer(r.store.LifecycleLock), Open: r.store.OpenRoute, RefusesDelete: r.store.RefusesDelete,
				Older: func(context.Context) (bool, error) { return c.older, nil }}
			svc.SetOperationClaimer(claimer)
			before, said := r.things("p"), r.ask(`SELECT status FROM database_instances`)
			err := svc.CancelDeletion(t.Context(), "p")
			if !errors.Is(err, c.want) {
				t.Fatalf("the customer reads %v, want %v", err, c.want)
			}
			if c.want == nil {
				r.takenBackStaysTakenBack(svc, claimer, before)
			} else if state := r.ask(`SELECT status FROM database_instances`); state != said {
				t.Errorf("refused, and the state is %s", state)
			}
		})
	}
}

// inTheSevenDays files a project whose delete waits out its seven days, after the first step.
func inTheSevenDays(t *testing.T, sets string) *rig {
	r := newRig(t)
	r.ready("p")
	r.project("p", domain.StatusActive)
	r.must(`INSERT INTO users (id, email, password_hash, username) VALUES ('u', 'u@example.test', 'x', 'u')`)
	if err := r.store.CreateOrg(t.Context(), &domain.Org{ID: "o", Name: "o", Slug: "o", Tier: domain.Free, OwnerID: "u"}); err != nil {
		t.Fatal(err)
	}
	r.asked("delete", "p", domain.StatusPendingDeletion)
	r.must(`UPDATE due_work SET done = '{close}', due_at = now() + interval '6 days'`)
	if sets != "" {
		r.must(sets)
	}
	return r
}

// takenBackStaysTakenBack: a second take-back, a resume, the new version back and the queue's end leave the project as it was,
// and a new delete goes all the way.
func (r *rig) takenBackStaysTakenBack(svc *service.ProvisioningService, claimer *service.OpenJobClaimer, before string) {
	t, ctx := r.t, r.t.Context()
	if err := svc.CancelDeletion(ctx, "p"); !errors.Is(err, service.ErrNotScheduledForDeletion) || r.ask(`SELECT status FROM database_instances`) != "PAUSED" {
		t.Errorf("a second take-back: %v", err)
	}
	release, free, err := claimer.Claim(ctx, "p", service.OperationResume)
	if err != nil || !free {
		t.Fatalf("a resume after it: %v, %v", free, err)
	}
	release()
	r.must(`UPDATE due_work SET due_at = now()`)
	start(t, r.dsn, "new-again")
	time.Sleep(2 * time.Second)
	if after := r.things("p"); after != before {
		t.Errorf("left before %s, after the new version came back %s", before, after)
	}
	r.must(`UPDATE due_work SET on_hold = false, lease_owner = NULL, lease_expires_at = NULL`)
	if err := r.store.EndTakenBack(ctx); err != nil || r.ask(`SELECT count(*) FROM due_work`) != "0" {
		t.Errorf("the job is not ended: %v", err)
	}
	r.asked("delete", "p", domain.StatusPendingDeletion)
	r.wait("p", "GONE")
}
