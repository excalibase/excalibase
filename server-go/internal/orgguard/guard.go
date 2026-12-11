// Package orgguard refuses to start compute for an organisation whose owner
// is abuse-suspended (EXC-843). The admin console's suspension stops the
// owner's apps; without this check any other member could start them again.
package orgguard

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Message is what the caller reads: plain, with no reason or account detail.
const Message = "This organisation is suspended. Contact support."

// ErrOrgSuspended is returned for any action that would start or restart compute.
var ErrOrgSuspended = errors.New(Message) //nolint:staticcheck // shown to the customer as a sentence

// ErrCheckUnavailable means the suspension could not be read. The action is
// refused: a suspension must not lapse because a read failed.
var ErrCheckUnavailable = errors.New("the organisation's standing could not be checked; try again")

// unavailable is ErrCheckUnavailable with what made the read fail.
func unavailable(err error) error { return fmt.Errorf("%w: %w", ErrCheckUnavailable, err) }

// IsRefusal reports whether err is one of the guard's refusals.
func IsRefusal(err error) bool {
	return errors.Is(err, ErrOrgSuspended) || errors.Is(err, ErrCheckUnavailable)
}

const defaultLookupTimeout = 3 * time.Second

// SuspendedOrgs lists the ids of orgs whose owner is abuse-suspended.
type SuspendedOrgs func(ctx context.Context) (map[string]bool, error)

// SuspendedUsers lists the ids of abuse-suspended accounts.
type SuspendedUsers func(ctx context.Context) (map[string]bool, error)

type overrideKey struct{}

// WithPlatformOverride marks ctx as acting for a platform admin, who may
// resume work in a suspended organisation.
func WithPlatformOverride(ctx context.Context) context.Context {
	return context.WithValue(ctx, overrideKey{}, true)
}

// Overridden reports whether ctx acts for a platform admin.
func Overridden(ctx context.Context) bool { return overridden(ctx) }

func overridden(ctx context.Context) bool {
	v, _ := ctx.Value(overrideKey{}).(bool)
	return v
}

// Guard answers whether a project belongs to a suspended account. A nil Guard allows everything.
type Guard struct {
	instances storage.InstanceStore
	// containers resolves a prj- id to its container; nil refuses such ids.
	containers storage.ContainerFinder
	orgs       SuspendedOrgs
	users      SuspendedUsers
	// orgSuspended reads one org's standing; nil reads the whole list.
	orgSuspended SuspendedOrg
	timeout      time.Duration

	// serving state: CheckServing sits on request paths, so it reads the
	// suspension state and each project's owner at most once per freshFor.
	servingTTL time.Duration
	// manyReplicas trusts a read for a second only: other pods change what this one cached.
	manyReplicas bool
	now          func() time.Time
	owners       *readCache[projectOwner]
	orgStanding  *readCache[bool]
	lists        *readCache[map[string]bool]
}

func New(instances storage.InstanceStore, orgs SuspendedOrgs) *Guard {
	return &Guard{instances: instances, orgs: orgs, timeout: defaultLookupTimeout,
		servingTTL: defaultServingTTL, now: time.Now,
		owners: newReadCache[projectOwner](), orgStanding: newReadCache[bool](), lists: newReadCache[map[string]bool]()}
}

// WithSuspendedUsers also refuses projects an abuse-suspended account created
// in someone else's org: the suspension stops those apps as well.
func (g *Guard) WithSuspendedUsers(users SuspendedUsers) *Guard {
	g.users = users
	return g
}

// WithContainers lets the guard answer for a project container id (prj-). Without
// it a prj- id cannot be resolved, so every check on one is refused rather than
// passed as an unknown project.
func (g *Guard) WithContainers(containers storage.ContainerFinder) *Guard {
	g.containers = containers
	return g
}

// SuspendedOrg says whether one org's owner is abuse-suspended.
type SuspendedOrg func(ctx context.Context, orgID string) (bool, error)

// WithSuspendedOrg lets a serving check read the one org it needs instead of
// the whole suspension list.
func (g *Guard) WithSuspendedOrg(org SuspendedOrg) *Guard {
	g.orgSuspended = org
	return g
}

// WithLookupTimeout bounds each suspension read.
func (g *Guard) WithLookupTimeout(timeout time.Duration) *Guard {
	g.timeout = timeout
	return g
}

// CheckProject refuses when the project's org owner or creator is suspended.
// An unknown project passes, so the caller's own not-found answer stands; a
// read that fails refuses.
func (g *Guard) CheckProject(ctx context.Context, projectID string) error {
	if g == nil || overridden(ctx) {
		return nil
	}
	owner, err := g.lookupOwner(ctx, projectID)
	if err != nil || !owner.known {
		return err
	}
	if err := g.CheckOrg(ctx, owner.orgID); err != nil {
		return err
	}
	return g.checkCreator(ctx, owner.ownerID)
}

// CheckOrg refuses when the org's owner is suspended.
func (g *Guard) CheckOrg(ctx context.Context, orgID string) error {
	if g == nil || overridden(ctx) || orgID == "" {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	orgs, err := g.orgs(lookupCtx)
	if err != nil {
		return unavailable(err)
	}
	if orgs[orgID] {
		return ErrOrgSuspended
	}
	return nil
}

// CheckCreator refuses when the account is abuse-suspended. It is for an account that owns something made now,
// such as a read replica, rather than one already recorded on a project.
func (g *Guard) CheckCreator(ctx context.Context, userID string) error {
	if g == nil || overridden(ctx) {
		return nil
	}
	return g.checkCreator(ctx, userID)
}

func (g *Guard) checkCreator(ctx context.Context, ownerID string) error {
	if g.users == nil || ownerID == "" {
		return nil
	}
	lookupCtx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	users, err := g.users(lookupCtx)
	if err != nil {
		return unavailable(err)
	}
	if users[ownerID] {
		return ErrOrgSuspended
	}
	return nil
}
