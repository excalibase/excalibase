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

type servingLists struct {
	orgs       map[string]bool
	at         time.Time
	generation uint64
	loaded     bool
}

type projectOwner struct {
	orgID, ownerID string
	status         string
	known          bool
	at             time.Time
	generation     uint64
}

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

// WithReplicas says how many pods share the platform database. From two up every
// check reads it: another pod's suspension or teardown never reaches this
// pod's Invalidate (EXC-916). What was read only answers when a read fails.
func (g *Guard) WithReplicas(replicas int) *Guard {
	g.everyCheck = replicas > 1
	return g
}

// CheckRunning is CheckServingUnlessAdmin that also says whether the project is
// still there to run, from the same read. A nil guard says it is.
func (g *Guard) CheckRunning(ctx context.Context, projectID string) (bool, error) {
	if g == nil {
		return true, nil
	}
	owner, err := g.projectOwnerOf(projectID, false)
	if err != nil {
		return false, err
	}
	if !owner.known || domain.IsNotServable(owner.status) {
		return false, nil
	}
	if overridden(ctx) {
		return true, nil
	}
	if err := g.refuseSuspended(ctx, owner, false); err != nil {
		return false, err
	}
	return true, nil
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
	owner, err := g.projectOwnerOf(projectID, fresh)
	if err != nil || !owner.known {
		return err
	}
	return g.refuseSuspended(ctx, owner, fresh)
}

func (g *Guard) refuseSuspended(ctx context.Context, owner projectOwner, fresh bool) error {
	lists, err := g.servingLists(ctx, fresh)
	if err != nil {
		return err
	}
	if lists.orgs[owner.orgID] {
		return ErrOrgSuspended
	}
	return nil
}

func (g *Guard) projectOwnerOf(projectID string, fresh bool) (projectOwner, error) {
	g.mu.Lock()
	cached, ok := g.projects[projectID]
	g.mu.Unlock()
	trusted := ok && !fresh && cached.generation == generation.Load() && g.now().Sub(cached.at) < g.servingTTL
	if trusted && !g.everyCheck {
		return cached, nil
	}
	gen := generation.Load()
	owner, err := g.lookupOwner(context.Background(), projectID)
	if err != nil {
		if trusted && cached.generation == generation.Load() {
			return cached, nil
		}
		return projectOwner{}, err
	}
	owner.at, owner.generation = g.now(), gen
	g.mu.Lock()
	if len(g.projects) >= maxCachedProjects {
		g.projects = map[string]projectOwner{}
	}
	g.projects[projectID] = owner
	g.mu.Unlock()
	return owner, nil
}

func (g *Guard) servingLists(ctx context.Context, fresh bool) (servingLists, error) {
	g.mu.Lock()
	cached := g.lists
	g.mu.Unlock()
	trusted := func(age time.Duration) bool {
		return cached.loaded && !fresh && cached.generation == generation.Load() && g.now().Sub(cached.at) < age
	}
	if !g.everyCheck && trusted(g.servingTTL) {
		return cached, nil
	}
	read, err := g.readLists(ctx)
	if err != nil {
		// A fresh check is asked because the last answer is not good enough, and
		// a copy older than the last Invalidate predates the change it announced.
		if trusted(maxListAge) {
			return cached, nil
		}
		return servingLists{}, fmt.Errorf("%w: %w", ErrCheckUnavailable, err)
	}
	g.mu.Lock()
	g.lists = read
	g.mu.Unlock()
	return read, nil
}

func (g *Guard) readLists(ctx context.Context) (servingLists, error) {
	// Taken before the read: an Invalidate during it leaves this copy stale.
	gen := generation.Load()
	lookupCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	orgs, err := g.orgs(lookupCtx)
	if err != nil {
		return servingLists{}, err
	}
	return servingLists{orgs: orgs, at: g.now(), generation: gen, loaded: true}, nil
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
	lookupCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	return finder.FindByProjectIDContext(lookupCtx, projectID)
}

func (g *Guard) containerOwner(ctx context.Context, containerID string) (projectOwner, error) {
	if g.containers == nil {
		return projectOwner{}, fmt.Errorf("%w: no container store", ErrCheckUnavailable)
	}
	lookupCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	container, err := g.containers.FindProject(lookupCtx, containerID)
	if errors.Is(err, storage.ErrContainerNotFound) {
		return projectOwner{}, nil
	}
	if err != nil {
		return projectOwner{}, fmt.Errorf("%w: read the container: %w", ErrCheckUnavailable, err)
	}
	return projectOwner{orgID: container.OrgID, ownerID: container.OwnerID, known: true}, nil
}
