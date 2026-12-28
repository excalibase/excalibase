package orgguard

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// generation counts the suspensions and unsuspends every guard in the process
// must read again for. Each guard keeps its own cache, so a change one made
// would otherwise stay unseen by the others until their TTL ran out.
var generation atomic.Uint64

// Invalidate makes every guard in the process read the suspension state again
// on its next serving check. A suspend or unsuspend calls it before it tells
// the engine and the auth service to forget the project (EXC-845): their
// re-read must not meet an answer cached before the change.
func Invalidate() { generation.Add(1) }

// defaultServingTTL bounds how stale a serving answer can be: a suspension
// stops serving, and an unsuspend restores it, within this long.
const defaultServingTTL = 5 * time.Second

// maxListAge bounds the last good suspension list when it cannot be read again.
// The project's own read ends an outage of the whole database at servingTTL.
const maxListAge = time.Minute

// maxCachedProjects bounds the per-project cache; past it the cache starts over.
const maxCachedProjects = 50000

// replicaServingTTL is how long one read answers from two replicas up: another
// pod's suspension lands within it, and a burst of checks shares one read.
const replicaServingTTL = time.Second

type projectOwner struct {
	orgID, ownerID string
	status         string
	known          bool
}

// liveReplicas is how many pods the heartbeats last showed alive (EXC-916).
var liveReplicas atomic.Int64

// SetLiveReplicas records how many pods are alive. More than one makes every
// guard in the process check as one told of two replicas does, whatever it was
// configured with: a pod scaled up by hand must not keep a cache another pod's
// suspension cannot clear.
func SetLiveReplicas(replicas int) { liveReplicas.Store(int64(replicas)) }

// WithClock replaces the guard's clock, for tests of the cache expiry.
func (g *Guard) WithClock(now func() time.Time) *Guard {
	g.now = now
	return g
}

// WithServingTTL sets how long CheckServing trusts what it read; zero reads every time.
func (g *Guard) WithServingTTL(ttl time.Duration) *Guard {
	g.servingTTL = ttl
	return g
}

// WithReplicas says how many pods share the platform database. From two up a
// read answers for replicaServingTTL only: another pod's suspension or teardown
// never reaches this pod's Invalidate (EXC-916).
func (g *Guard) WithReplicas(replicas int) *Guard {
	g.manyReplicas = replicas > 1
	return g
}

// freshFor is how long a read answers before the next check reads again.
func (g *Guard) freshFor() time.Duration {
	if g.manyReplicas || liveReplicas.Load() > 1 {
		return min(g.servingTTL, replicaServingTTL)
	}
	return g.servingTTL
}

// CheckRunning is CheckServingUnlessAdmin that also says whether the project is
// still there to run, from the same read. A nil guard says it is.
func (g *Guard) CheckRunning(ctx context.Context, projectID string) (bool, error) {
	running, _, err := g.CheckRunningStatus(ctx, projectID)
	return running, err
}

// CheckRunningStatus is CheckRunning that also hands back the status the same
// read found, for a caller that treats a project that exists but is not ACTIVE
// differently from one that is gone. The status is empty for a project
// container, which has none on the guard, and for a project that is not there.
func (g *Guard) CheckRunningStatus(ctx context.Context, projectID string) (running bool, status string, err error) {
	if g == nil {
		return true, "", nil
	}
	owner, err := g.projectOwnerOf(ctx, projectID, false)
	if err != nil {
		return false, "", err
	}
	if !owner.known || domain.IsNotServable(owner.status) {
		return false, owner.status, nil
	}
	if overridden(ctx) {
		return true, owner.status, nil
	}
	if err := g.refuseSuspended(ctx, owner, false); err != nil {
		return false, owner.status, err
	}
	return true, owner.status, nil
}

// CheckServing refuses while the owner of the project's org is suspended. It
// keys on the org owner alone: a suspended account that merely created a
// project in a good-standing org must not take that org's project down.
// (CheckProject, for starting compute, still refuses a suspended creator.)
// Unlike CheckProject it is for what the platform serves rather than starts,
// so a platform admin's override does not apply: the engine and the auth
// service ask on behalf of nobody.
//
// An unknown project passes; the caller's own not-found stands. When the
// suspension list cannot be read the last good copy answers for maxListAge;
// after that, or with none, the call is refused with ErrCheckUnavailable.
func (g *Guard) CheckServing(ctx context.Context, projectID string) error {
	return g.checkServing(ctx, projectID, false)
}

// CheckServingFresh is CheckServing that trusts no cached read, for the moment
// before a write that would serve a project, and for deciding whether an
// unsuspend may restore it.
func (g *Guard) CheckServingFresh(ctx context.Context, projectID string) error {
	return g.checkServing(ctx, projectID, true)
}

// CheckServingUnlessAdmin is CheckServing for work done on a person's behalf:
// a platform admin acting on the project may still run it, as for every other
// start (EXC-843). A timer, a public request or a service call carries no
// override, so none of those is let through.
func (g *Guard) CheckServingUnlessAdmin(ctx context.Context, projectID string) error {
	if overridden(ctx) {
		return nil
	}
	return g.CheckServing(ctx, projectID)
}

// CheckServingFreshUnlessAdmin is CheckServingFresh with the admin's override.
func (g *Guard) CheckServingFreshUnlessAdmin(ctx context.Context, projectID string) error {
	if overridden(ctx) {
		return nil
	}
	return g.CheckServingFresh(ctx, projectID)
}

func (g *Guard) checkServing(ctx context.Context, projectID string, fresh bool) error {
	if g == nil {
		return nil
	}
	owner, err := g.projectOwnerOf(ctx, projectID, fresh)
	if err != nil || !owner.known {
		return err
	}
	return g.refuseSuspended(ctx, owner, fresh)
}

func (g *Guard) refuseSuspended(ctx context.Context, owner projectOwner, fresh bool) error {
	suspended, err := g.orgIsSuspended(ctx, owner.orgID, fresh)
	if err != nil {
		return err
	}
	if suspended {
		return ErrOrgSuspended
	}
	return nil
}

// projectOwnerOf answers the project's owner, from the last read for 5 s when
// the platform database cannot be read.
func (g *Guard) projectOwnerOf(ctx context.Context, projectID string, fresh bool) (projectOwner, error) {
	return cachedRead(ctx, g, g.owners, projectID, fresh, g.servingTTL, func(ctx context.Context) (projectOwner, error) {
		return g.lookupOwner(ctx, projectID)
	})
}

// orgIsSuspended reads the one org when the guard can, else the whole list. A
// last good answer stands for maxListAge when it cannot be read.
func (g *Guard) orgIsSuspended(ctx context.Context, orgID string, fresh bool) (bool, error) {
	if g.orgSuspended == nil {
		orgs, err := cachedRead(ctx, g, g.lists, "", fresh, maxListAge, g.readList)
		return orgs[orgID], err
	}
	if orgID == "" {
		return false, nil
	}
	return cachedRead(ctx, g, g.orgStanding, orgID, fresh, maxListAge, func(ctx context.Context) (bool, error) {
		suspended, err := storage.Within(ctx, g.timeout, func(ctx context.Context) (bool, error) {
			return g.orgSuspended(ctx, orgID)
		})
		if err != nil {
			return false, unavailable(err)
		}
		return suspended, nil
	})
}

func (g *Guard) readList(ctx context.Context) (map[string]bool, error) {
	orgs, err := storage.Within(ctx, g.timeout, g.orgs)
	if err != nil {
		return nil, unavailable(err)
	}
	return orgs, nil
}

// lookupOwner reads the org and creator behind a database id or a container id.
// A project that does not exist is not known, and the caller's own not-found
// stands; a read that fails is ErrCheckUnavailable.
func (g *Guard) lookupOwner(ctx context.Context, projectID string) (projectOwner, error) {
	if domain.IsContainerID(projectID) {
		return g.containerOwner(ctx, projectID)
	}
	inst, err := g.findInstance(ctx, projectID)
	if err != nil {
		return projectOwner{}, fmt.Errorf("%w: read the project: %w", ErrCheckUnavailable, err)
	}
	if inst == nil {
		return projectOwner{}, nil
	}
	return projectOwner{orgID: inst.OrgID, ownerID: inst.OwnerID, status: inst.Status, known: true}, nil
}

// instanceFinder reads a project's row and gives up with ctx; the platform store is one.
type instanceFinder interface {
	FindByProjectIDContext(ctx context.Context, projectID string) (*domain.DatabaseInstance, error)
}

// findInstance bounds the read, so a database that hangs is an unreadable one.
func (g *Guard) findInstance(ctx context.Context, projectID string) (*domain.DatabaseInstance, error) {
	finder, ok := g.instances.(instanceFinder)
	if !ok {
		return g.instances.FindByProjectID(projectID)
	}
	return storage.Within(ctx, g.timeout, func(ctx context.Context) (*domain.DatabaseInstance, error) {
		return finder.FindByProjectIDContext(ctx, projectID)
	})
}

func (g *Guard) containerOwner(ctx context.Context, containerID string) (projectOwner, error) {
	if g.containers == nil {
		return projectOwner{}, fmt.Errorf("%w: no container store", ErrCheckUnavailable)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	container, err := storage.Within(lookupCtx, g.timeout, func(ctx context.Context) (*domain.Project, error) {
		return g.containers.FindProject(ctx, containerID)
	})
	if errors.Is(err, storage.ErrContainerNotFound) {
		return projectOwner{}, nil
	}
	if err != nil {
		return projectOwner{}, fmt.Errorf("%w: read the container: %w", ErrCheckUnavailable, err)
	}
	return projectOwner{orgID: container.OrgID, ownerID: container.OwnerID, known: true}, nil
}
