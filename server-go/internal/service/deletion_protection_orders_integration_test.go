//go:build integration

package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// A moment is between what a click read and what it writes.
const (
	beforeProtecting = "the protection"
	beforeRequest    = "the request"
	beforeStop       = "the stop"
	beforeSchedule   = "the schedule"
	beforeClaim      = "the claim"
)

// stoppedAt is the platform's store that runs do once, just before the write of its moment.
type stoppedAt struct {
	*postgres.Store
	moment string
	do     func()
}

func (s *stoppedAt) at(moment string) {
	if s.moment == moment {
		runOnce(&s.do)
	}
}

func (s *stoppedAt) WriteDeletionProtection(projectID string, on bool, expected string) error {
	s.at(beforeProtecting)
	return s.Store.WriteDeletionProtection(projectID, on, expected)
}

func (s *stoppedAt) RecordDeletionRequest(row *domain.DatabaseInstance) error {
	s.at(beforeRequest)
	return s.Store.RecordDeletionRequest(row)
}

func (s *stoppedAt) BeginDeletion(projectID string, deleteBackups *bool) (bool, error) {
	s.at(beforeClaim)
	return s.Store.BeginDeletion(projectID, deleteBackups)
}

func (s *stoppedAt) before(row *domain.DatabaseInstance) {
	if row.Status == string(domain.StatusPendingDeletion) {
		s.at(beforeSchedule)
	} else if row.PauseReason == PauseReasonDeletion {
		s.at(beforeStop)
	}
}

func (s *stoppedAt) Update(row *domain.DatabaseInstance) error {
	s.before(row)
	return s.Store.Update(row)
}

func (s *stoppedAt) UpdateIfStatus(row *domain.DatabaseInstance, expected string) error {
	s.before(row)
	return s.Store.UpdateIfStatus(row, expected)
}

// appsStopping runs act while the delete stops the project's apps: it is recorded and not scheduled.
type appsStopping struct{ act func() }

func (a *appsStopping) StopProjectWorkloads(context.Context, string) error {
	runOnce(&a.act)
	return nil
}

func (a *appsStopping) RestartFunctionRuntime(context.Context, string) error { return nil }

type clickWorld struct {
	*deleteNowWorld
	store *stoppedAt
}

// newClickWorld is an unprotected project on a real platform database, with the service and the pause of production.
func newClickWorld(t *testing.T, status domain.ProvisioningStage) *clickWorld {
	t.Helper()
	w := newDeleteNowWorld(t)
	unprotect(t, w.pg, w.project)
	if status != domain.StatusActive {
		row := readRow(t, w)
		row.Status = string(status)
		if err := w.pg.Update(row); err != nil {
			t.Fatal(err)
		}
	}
	c := &clickWorld{deleteNowWorld: w, store: &stoppedAt{Store: w.pg}}
	w.svc.store = c.store
	c.newLeases()
	return c
}

// newLeases gives every click from here on leases of its own, as on a second server once the first has lost its lease.
func (c *clickWorld) newLeases() {
	claims := newInProcessOperationClaimer()
	c.svc.SetOperationClaimer(claims)
	pauser := &fakePauser{}
	pauses := NewPauseService(PauseServiceConfig{Instances: c.store, Backups: &fakeBackupTrigger{}, Claimer: claims,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeK8s: pauser, domain.ModeDocker: pauser}})
	pauses.SetBackgroundRunner(func(run func()) { run() })
	c.svc.SetDeletionPauser(pauses)
}

func (c *clickWorld) protect() error { return c.svc.SetDeletionProtection(c.project, true) }

func (c *clickWorld) deleteIn7Days() error {
	_, err := c.svc.ScheduleDeletion(context.Background(), c.project, DeprovisionOptions{})
	return err
}

func (c *clickWorld) deleteNow() error {
	return c.svc.DeleteNow(context.Background(), c.project, DeprovisionOptions{})
}

// requireOne fails unless exactly one click was told yes and the project is as that one was told.
func (c *clickWorld) requireOne(t *testing.T, protectErr, deleteErr error) {
	t.Helper()
	row, err := c.pg.FindByProjectID(c.project)
	if err != nil {
		t.Fatal(err)
	}
	status, on := "GONE", false
	if row != nil {
		status, on = row.Status, isProtected(row)
	}
	t.Logf("RESULT protect: %v | delete: %v | %s, protected %t", protectErr, deleteErr, status, on)
	going := status == "GONE" || status == string(domain.StatusPendingDeletion)
	if (protectErr == nil) == (deleteErr == nil) || on != (protectErr == nil) || going != (deleteErr == nil) {
		t.Fatalf("protect: %v, delete: %v, the project is %s, protected %t; want one yes, and the project as it says", protectErr, deleteErr, status, on)
	}
}

var (
	bothLeases = map[string]bool{"lease held": false, "lease lost": true}
	onlyLost   = map[string]bool{"lease lost": true}
)

func eachStart(t *testing.T, leases map[string]bool, run func(*testing.T, *clickWorld, bool)) {
	for name, status := range map[string]domain.ProvisioningStage{"running": domain.StatusActive, "paused": domain.StatusPaused, "stopping": domain.StatusPausing} {
		for lease, lost := range leases {
			t.Run(name+", "+lease, func(t *testing.T) { run(t, newClickWorld(t, status), lost) })
		}
	}
}

// The protecting click has read a project nobody deletes, and the whole delete comes before its write.
func TestADeleteBetweenTheProtectionsReadAndItsWrite(t *testing.T) {
	for name, del := range map[string]func(*clickWorld) error{"in 7 days": (*clickWorld).deleteIn7Days, "now": (*clickWorld).deleteNow} {
		t.Run(name, func(t *testing.T) {
			eachStart(t, bothLeases, func(t *testing.T, c *clickWorld, lost bool) {
				var deleteErr error
				c.store.moment, c.store.do = beforeProtecting, func() {
					if lost {
						c.newLeases()
					}
					deleteErr = del(c)
				}
				protectErr := c.protect()
				if c.store.do != nil {
					t.Fatal("the protection wrote nothing")
				}
				c.requireOne(t, protectErr, deleteErr)
			})
		})
	}
}

// The protecting click has read before the delete, and its write comes while the delete stops the apps. That needs a
// lost lease: the delete does not begin while the click holds its own.
func TestTheProtectionsWriteWhileADeleteStopsTheApps(t *testing.T) {
	eachStart(t, onlyLost, func(t *testing.T, c *clickWorld, _ bool) {
		read, write, answer := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		c.store.moment, c.store.do = beforeProtecting, func() { close(read); <-write }
		go func() { answer <- c.protect() }()
		<-read
		c.newLeases()
		var protectErr error
		c.svc.SetProjectWorkloadStopper(&appsStopping{func() { close(write); protectErr = <-answer }})
		c.requireOne(t, protectErr, c.deleteIn7Days())
	})
}

// The protecting click comes once the delete has won: while it stops the apps, and after it is done.
func TestTheProtectionAfterADeleteHasWon(t *testing.T) {
	eachStart(t, bothLeases, func(t *testing.T, c *clickWorld, lost bool) {
		var during error
		c.svc.SetProjectWorkloadStopper(&appsStopping{func() {
			if lost {
				c.newLeases()
			}
			during = c.protect()
		}})
		deleteErr := c.deleteIn7Days()
		c.requireOne(t, during, deleteErr)
		c.requireOne(t, c.protect(), deleteErr)
	})
}

// The delete has read a project nobody protects, and the whole protecting click comes before one of its writes.
func TestAProtectionBetweenTheDeletesReadAndItsWrite(t *testing.T) {
	for moment, del := range map[string]func(*clickWorld) error{
		beforeRequest: (*clickWorld).deleteIn7Days, beforeStop: (*clickWorld).deleteIn7Days, beforeSchedule: (*clickWorld).deleteIn7Days, beforeClaim: (*clickWorld).deleteNow,
	} {
		t.Run(moment, func(t *testing.T) {
			eachStart(t, bothLeases, func(t *testing.T, c *clickWorld, lost bool) {
				var protectErr error
				c.store.moment, c.store.do = moment, func() {
					if lost {
						c.newLeases()
					}
					protectErr = c.protect()
				}
				deleteErr := del(c)
				if c.store.do != nil {
					t.Fatalf("the delete never came to %s", moment)
				}
				c.requireOne(t, protectErr, deleteErr)
			})
		})
	}
}
