package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// The steps outside that dyingServer's stand-ins do not name, and those that fail.
type steppedPauser struct {
	dyingPauser
	gone bool
}

func (p steppedPauser) WorkloadStopped(context.Context, string, string) (bool, error) {
	p.do("workload looked at")
	return true, nil
}

func (p steppedPauser) BringBack(context.Context, *domain.DatabaseInstance, config.TierConfig) (string, error) {
	p.do("container made")
	if p.gone {
		return "", domain.ErrDatabaseDataGone
	}
	return "new-id", nil
}

type failedBackups struct{ dyingBackups }

func (b failedBackups) BackupStatus(context.Context, string, string) (string, error) {
	b.do("backup looked at")
	return backupStatusFailed, nil
}

type steppedPort struct {
	*dyingServer
	fail error
}

func (p steppedPort) Withdraw(context.Context, *domain.DatabaseInstance) error {
	p.do("port off")
	return p.fail
}
func (p steppedPort) Publish(context.Context, *domain.DatabaseInstance) error {
	p.do("port on")
	return p.fail
}
func (p steppedPort) Release(context.Context, *domain.DatabaseInstance) error { return nil }

type everyWrite struct {
	name    string
	from    domain.ProvisioningStage
	deletes bool // a deletion is recorded on the row
	backups bool // the last backup fails
	port    error
	gone    bool
	run     func(*PauseService) error
}

func everyRun() []everyWrite {
	pause := func(s *PauseService) error {
		return s.Pause(context.Background(), observedPauseProject, domain.PauseReasonManual)
	}
	forDeletion := func(s *PauseService) error {
		return s.PauseForDeletion(context.Background(), observedPauseProject, func(context.Context) error { return nil })
	}
	again := func(reason string) func(*PauseService) error {
		return func(s *PauseService) error {
			return s.PauseStuck(context.Background(), observedPauseProject, reason, func() error { return nil })
		}
	}
	resume := func(s *PauseService) error { return s.Resume(context.Background(), observedPauseProject) }
	portFails := errors.New("port: connection refused")
	return []everyWrite{
		{name: "pause", from: domain.StatusActive, run: pause},
		{name: "pause, its backup fails", from: domain.StatusActive, backups: true, run: pause},
		{name: "pause, its port fails", from: domain.StatusActive, port: portFails, run: pause},
		{name: "pause again, its backup fails", from: domain.StatusPausing, backups: true, run: again(domain.PauseReasonManual)},
		{name: "pause for a deletion", from: domain.StatusActive, deletes: true, run: forDeletion},
		{name: "pause for a deletion, its backup fails", from: domain.StatusActive, deletes: true, backups: true, run: forDeletion},
		{name: "pause for a deletion again, its backup fails", from: domain.StatusPausing, deletes: true, backups: true, run: again(PauseReasonDeletion)},
		{name: "resume", from: domain.StatusPaused, run: resume},
		{name: "resume, its port fails", from: domain.StatusPaused, port: portFails, run: resume},
		{name: "resume that finds no data", from: domain.StatusPaused, gone: true, run: resume},
		{name: "resume that takes a deletion back", from: domain.StatusPaused, deletes: true, run: resume},
		{name: "resume that takes a deletion back, its port fails", from: domain.StatusPaused, deletes: true, port: portFails, run: resume},
	}
}

// hangsAt runs k and loses its lease in the n-th thing it does (0: in none). Meanwhile the project's owner went on:
// a newer run stands in the same status. It answers what was done and whose row is left.
func (k everyWrite) hangsAt(t *testing.T, n int) ([]string, *domain.DatabaseInstance) {
	t.Helper()
	l, d, lost := newCutLab(t, k.from), &dyingServer{}, false
	l.backups.statuses = nil
	inst := l.row(t)
	if k.deletes {
		at := time.Now()
		inst.DeletionScheduledAt, inst.PauseReason = &at, PauseReasonDeletion
	}
	if err := l.files.Update(inst); err != nil {
		t.Fatal(err)
	}
	d.onDo = func(string) {
		if len(d.did) != n {
			return
		}
		lost = true
		newer := l.row(t)
		newer.PauseReason, newer.CurrentStep, newer.FailureReason, newer.DeletionScheduledAt = "newer", "newer", "", nil
		if err := l.files.Update(newer); err != nil {
			t.Error(err)
		}
	}
	s := l.server(d)
	s.claimer, s.endpoints = losingClaimer{&lost}, steppedPort{d, k.port}
	s.pausers = map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: steppedPauser{dyingPauser{d}, k.gone}}
	if k.backups {
		s.backups = failedBackups{dyingBackups{d, l.backups}}
	}
	s.SetDatabaseReturnPlans(returnPlan{})
	s.OnDeletionDropped(func(context.Context, string) { d.do("apps on") })
	err := k.run(s)
	t.Logf("cut at %d: %v; err %v", n, d.did, err)
	return d.did, l.row(t)
}

// leavesTheNewerRow cuts k at each step of an undisturbed run and answers those steps.
func (k everyWrite) leavesTheNewerRow(t *testing.T) []string {
	did, _ := k.hangsAt(t, 0)
	for n := range did {
		if _, row := k.hangsAt(t, n+1); row.PauseReason != "newer" || row.CurrentStep != "newer" {
			t.Errorf("hung in %q (%d of %d): its row is written over: %s %q at %q, deletion asked %v",
				did[n], n+1, len(did), row.Status, row.PauseReason, row.CurrentStep, row.DeletionScheduledAt)
		}
	}
	return did
}

// Whatever step a pause or a resume hangs in, one that comes back without its lease leaves the row of the newer run.
// The steps are read from an undisturbed run, so a step or a write added later is cut too.
func TestARunWithoutItsLeaseWritesNothingAtAnyStep(t *testing.T) {
	var reached []string
	for _, k := range everyRun() {
		t.Run(k.name, func(t *testing.T) { reached = append(reached, k.leavesTheNewerRow(t)...) })
	}
	for _, step := range []string{"watcher off", "port off", "port on", "apps on", "container made", "workload looked at"} {
		if !slices.Contains(reached, step) {
			t.Errorf("no run came to %q", step)
		}
	}
}
