package service

import (
	"context"
	"log"
	"runtime/debug"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ProvisionInBackground admits the project as Provision does and answers as
// soon as its row exists, PROVISIONING; the build then runs detached from the
// request, and its outcome — ACTIVE, or FAILED with the reason — is on the
// project's status. A build takes longer than a browser waits for one request.
func (s *ProvisioningService) ProvisionInBackground(ctx context.Context, req domain.ProvisioningRequest) (*domain.ProvisioningResponse, error) {
	if err := s.orgGuard.CheckOrg(ctx, req.OrgID); err != nil {
		return nil, err
	}
	if req.NoDatabase {
		return s.provisionWithoutDatabase(ctx, req)
	}
	admitCtx, cancel := context.WithTimeout(ctx, storage.PoolWait)
	defer cancel()
	admitted, err := s.admitProject(admitCtx, req)
	if err != nil {
		return nil, err
	}
	accepted := acceptedResponse(admitted.inst)
	buildCtx := context.WithoutCancel(ctx)
	s.startInBackground(func() {
		// The lease is the proof the build is alive: it is given back when the build ends, and is lost
		// with the process, which is what lets another pod settle a create that died.
		defer admitted.release()
		if _, err := admitted.build(buildCtx); err != nil {
			log.Printf("provisioning of %s did not finish: %v", accepted.ProjectID, err)
		}
	})
	return accepted, nil
}

// startInBackground runs an accepted build detached from its request. Nothing
// is left to catch a panic there, and it would take the whole control plane.
func (s *ProvisioningService) startInBackground(f func()) {
	guarded := func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("ERROR: background work panicked: %v\n%s", r, debug.Stack())
			}
		}()
		f()
	}
	if s.runInBackground != nil {
		s.runInBackground(guarded)
		return
	}
	go guarded()
}

// SetBackgroundRunner replaces how accepted builds are started (tests).
func (s *ProvisioningService) SetBackgroundRunner(run func(func())) { s.runInBackground = run }

// admittedProject is a project whose row exists and whose database is still to be built.
type admittedProject struct {
	svc   *ProvisioningService
	start time.Time
	inst  *domain.DatabaseInstance
	req   domain.ProvisioningRequest
	prov  provisioner.DatabaseProvisioner
	tier  config.TierConfig
	fail  provisionFailureHandler
	opts  RegistrationOptions
	// leaseRelease gives back the lease held for the build. It is safe to call twice: the build gives it
	// back as soon as nothing can fail, and whoever started the build does so again when it ends.
	leaseRelease func()
	// countAs overrides the operation a failure is counted as.
	countAs string
}

// holdUntilRegistered keeps the lease for the build and answers the release its caller defers. The next
// operation may hold the project by then, so the lease is given back once only.
func (a *admittedProject) holdUntilRegistered(release func()) func() {
	a.leaseRelease = sync.OnceFunc(release)
	return a.leaseRelease
}

// release gives the build's lease back.
func (a *admittedProject) release() {
	if a.leaseRelease != nil {
		a.leaseRelease()
	}
}

// failed records a build that ends failed, and counts it once the row says so.
func (a *admittedProject) failed(ctx context.Context, inst *domain.DatabaseInstance, req domain.ProvisioningRequest,
	err error, pc *provisioner.ProvisionContext) *domain.ProvisioningResponse {
	resp := a.fail(ctx, inst, req, err, pc)
	a.svc.countWrittenFailure(a.operation(), resp, err)
	return resp
}

// countWrittenFailure counts a failed build once the row says what the answer does. A write that did not land
// leaves the build to the recovery pass, which counts it.
func (s *ProvisioningService) countWrittenFailure(operation string, resp *domain.ProvisioningResponse, err error) {
	stored, readErr := s.store.FindByProjectID(resp.ProjectID)
	if readErr == nil && stored != nil && stored.Status == resp.Status && stored.FailureReason == resp.FailureReason {
		countFailedOperation(operation, resp.ProjectID, err)
	}
}

// operation is what a failure of this build is counted as.
func (a *admittedProject) operation() string {
	switch {
	case a.countAs != "":
		return a.countAs
	case a.opts.AddingDatabase:
		return metrics.OperationAddDatabase
	}
	return metrics.OperationCreate
}

func (a *admittedProject) build(ctx context.Context) (*domain.ProvisioningResponse, error) {
	a.opts.Registered = a.release
	return a.svc.buildDatabase(ctx, a)
}

// admitProject validates the request and creates the project's row, which is
// what admits it to the organisation, before any cluster resource exists.
func (s *ProvisioningService) admitProject(ctx context.Context, req domain.ProvisioningRequest) (*admittedProject, error) {
	// Pass req by pointer so prepareProvisioning's defaults (e.g. R2
	// backup config injected when req.Backup is nil) propagate to the
	// downstream prov.Provision call. Otherwise the mutated copy is
	// scoped to the helper and the cluster comes up without backup.
	start := time.Now()
	inst, prov, tier, err := s.prepareProvisioning(ctx, &req)
	if err != nil {
		metrics.ObserveProvision(start, err)
		return nil, err
	}

	// From this point on, req.ProjectName is replaced with the generated opaque
	// ref so the provisioner and all downstream callers use the K8s-safe ID.
	// The user's display name is preserved on inst.ProjectName.
	req.ProjectName = inst.ProjectID

	// The lease is taken before the row exists, so a row anyone can see is one whose builder holds it:
	// a PROVISIONING project whose lease is free is a build that died. It covers the image pull too.
	release, err := s.holdCreate(ctx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := s.createProjectRow(ctx, inst, inst.Tier); err != nil {
		release()
		return nil, err
	}
	admitted := &admittedProject{svc: s, start: start, inst: inst, req: req, prov: prov, tier: tier,
		fail: s.handleProvisionFailure}
	admitted.holdUntilRegistered(release)
	return admitted, nil
}
