package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// openPort is a project whose customer opened its public port, with what a suspension and a release do to it.
type openPort struct {
	step      *SuspendedEndpoints
	inst      *domain.DatabaseInstance
	suspended bool
	isOpen    func() bool
}

func newOpenPort(t *testing.T, svc *DBEndpointService, inst *domain.DatabaseInstance, isOpen func() bool) *openPort {
	t.Helper()
	p := &openPort{inst: inst, isOpen: isOpen}
	if _, err := svc.SetPublic(context.Background(), inst.ProjectID, true); err != nil {
		t.Fatal(err)
	}
	inst.OrgID = "org-failed"
	instances := fakestore.NewInstances()
	instances.Items[inst.ProjectID] = inst
	guard := orgguard.New(instances, func(context.Context) (map[string]bool, error) {
		return map[string]bool{"org-failed": p.suspended}, nil
	})
	p.step = NewSuspendedEndpoints(instances, svc, guard, nil)
	return p
}

func (p *openPort) suspend(t *testing.T) {
	t.Helper()
	p.suspended = true
	if err := p.step.Stop(context.Background(), p.inst.ProjectID); err != nil || p.isOpen() {
		t.Fatalf("suspend: %v, port open %v", err, p.isOpen())
	}
}

func (p *openPort) restore() error {
	return p.step.Restore(orgguard.WithPlatformOverride(context.Background()), p.inst.ProjectID)
}

func (p *openPort) fail() { p.inst.Status = string(domain.StageFailed) }

func openPorts(t *testing.T) map[string]*openPort {
	t.Helper()
	pg, my := newEndpointHarness(t, string(domain.StatusActive)), newMySQLEndpointFixture(t)
	return map[string]*openPort{
		"Postgres": newOpenPort(t, pg.svc, pg.instance, func() bool { return pg.serviceExists(t) }),
		"MySQL": newOpenPort(t, my.svc, my.inst, func() bool {
			_, open := my.kube.PublicDBServices[my.inst.Namespace+"/"+my.inst.ProjectID+"-mysql-public"]
			return open
		}),
	}
}

// A failed upgrade leaves the database and its public port; a release gives the port back whenever the upgrade failed.
func TestAReleaseOpensThePortOfAProjectWhoseUpgradeFailed(t *testing.T) {
	for _, failedFirst := range []bool{true, false} {
		for engine, p := range openPorts(t) {
			if failedFirst {
				p.fail()
			}
			p.suspend(t)
			p.fail()
			p.suspended = false
			if err := p.restore(); err != nil || !p.isOpen() {
				t.Errorf("%s, failed before the suspension %v: release %v, port open %v", engine, failedFirst, err, p.isOpen())
			}
		}
	}
}

func TestTheFailedProjectOfASuspendedAccountStaysClosed(t *testing.T) {
	for engine, p := range openPorts(t) {
		p.fail()
		p.suspend(t)
		if err := p.restore(); err != nil || p.isOpen() {
			t.Errorf("%s, still suspended: %v, port open %v", engine, err, p.isOpen())
		}
		p.suspended = false
		if err := p.restore(); err != nil {
			t.Fatal(err)
		}
		p.suspend(t)
		if err := p.restore(); err != nil || p.isOpen() {
			t.Errorf("%s, suspended again: %v, port open %v", engine, err, p.isOpen())
		}
	}
}

// The upgrade fails while the release waits for the project: read under the lease, the port is opened all the same.
func TestAReleaseOpensThePortOfAProjectThatFailsMeanwhile(t *testing.T) {
	for engine, p := range openPorts(t) {
		p.suspend(t)
		p.suspended = false
		p.step.claimer = &onClaimClaimer{inner: NewInProcessOperationClaimer(), hook: p.fail}
		if err := p.restore(); err != nil || !p.isOpen() {
			t.Errorf("%s: release %v, port open %v", engine, err, p.isOpen())
		}
	}
}

// Nothing is opened that was not open: a first build that failed has no public port, and on a single host a failed
// project's container may be stopped on purpose.
func TestAReleaseOpensNothingForAProjectThatNeverHadAPort(t *testing.T) {
	h := newEndpointHarness(t, string(domain.StageFailed))
	instances := fakestore.NewInstances()
	instances.Items[endpointProject] = h.instance
	if err := NewSuspendedEndpoints(instances, h.svc, nil, nil).Restore(context.Background(), endpointProject); err != nil || h.serviceExists(t) {
		t.Errorf("never public: %v, port open %v", err, h.serviceExists(t))
	}
	h.instance.DeploymentMode = domain.ModeDocker
	endpoints := &recordingEndpoints{}
	if err := NewSuspendedEndpoints(instances, endpoints, nil, nil).Restore(context.Background(), endpointProject); err != nil || len(endpoints.published) != 0 {
		t.Errorf("single host: %v, published %v", err, endpoints.published)
	}
}

// A port that could not be opened is reported, so the release asks again.
func TestAFailedProjectsPortThatCannotBeOpenedIsAskedAgain(t *testing.T) {
	h := newEndpointHarness(t, string(domain.StatusActive))
	p := newOpenPort(t, h.svc, h.instance, func() bool { return h.serviceExists(t) })
	p.fail()
	p.suspend(t)
	p.suspended = false
	h.kube.EnsurePublicDBError = errors.New("no answer")
	if err := p.restore(); err == nil {
		t.Fatal("a port that was not opened is not reported")
	}
	h.kube.EnsurePublicDBError = nil
	if err := p.restore(); err != nil || !p.isOpen() {
		t.Fatalf("asked again: %v, port open %v", err, p.isOpen())
	}
}
