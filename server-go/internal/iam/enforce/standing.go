package enforce

import (
	"context"
	"errors"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

var errNoGrantSource = errors.New("no store to read the policies from")

// grantReader reads one person's grants in one org. A failed read is an error, never a shorter list.
type grantReader func(ctx context.Context, orgID, userID string) ([]iam.Grant, error)

// keyReader reads the policy of the request's key for a decision in one org; none when there is no key policy.
type keyReader func(ctx context.Context, orgID string) ([]iam.Grant, error)

func noKeyPolicy(context.Context, string) ([]iam.Grant, error) { return nil, nil }

// loadGrants reads the person's attachments in the org through the gate's own cache of documents.
func (g *Gate) loadGrants(ctx context.Context, orgID, userID string) ([]iam.Grant, error) {
	if g.grants == nil || orgID == "" || userID == "" {
		return nil, errNoGrantSource
	}
	grants, err := iam.LoadGrants(ctx, g.grants, g.cache, orgID, userID)
	if err == nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return grants, err
}

// ForProject is the person's standing on one project; see policyctx.Checker.
func (g *Gate) ForProject(ctx context.Context, userID, projectID string) policyctx.Standing {
	return g.standingOf(ctx, userID, g.projectResolver(projectID), g.loadGrants, keyPolicy{}, noKeyPolicy)
}

// ForOrg is the person's standing on the org itself; see policyctx.Checker.
func (g *Gate) ForOrg(ctx context.Context, userID, orgID string) policyctx.Standing {
	return g.standingOf(ctx, userID, orgResolver(orgID), g.loadGrants, keyPolicy{}, noKeyPolicy)
}

func orgResolver(orgID string) func(context.Context) decision.Resource {
	return func(context.Context) decision.Resource { return decision.OrgResource(orgID) }
}

func (g *Gate) projectResolver(projectID string) func(context.Context) decision.Resource {
	return func(ctx context.Context) decision.Resource {
		if g.directory == nil {
			return decision.Resource{Kind: decision.KindUnresolved, Unavailable: true}
		}
		return decision.ResolveProject(ctx, g.directory, projectID)
	}
}

// requestReads is the checker of one request: everything one request reads about one person's grants is read
// once, whether the gate or a gate below it asks first.
type requestReads struct {
	*Gate
	mu      sync.Mutex
	grants  map[string]*grantsRead
	key     keyPolicy
	keyRead keyRead
}

type grantsRead struct {
	once   sync.Once
	grants []iam.Grant
	err    error
}

func newRequestReads(gate *Gate, key keyPolicy) *requestReads {
	return &requestReads{Gate: gate, grants: map[string]*grantsRead{}, key: key}
}

// load is the grants of the person in the org, read on first use.
func (q *requestReads) load(ctx context.Context, orgID, userID string) ([]iam.Grant, error) {
	key := orgID + "\x00" + userID
	q.mu.Lock()
	read := q.grants[key]
	if read == nil {
		read = &grantsRead{}
		q.grants[key] = read
	}
	q.mu.Unlock()
	read.once.Do(func() { read.grants, read.err = q.Gate.loadGrants(ctx, orgID, userID) })
	return read.grants, read.err
}

// ForProject is the person's standing on one project, over the reads this request already made.
func (q *requestReads) ForProject(ctx context.Context, userID, projectID string) policyctx.Standing {
	return q.standingOf(ctx, userID, q.projectResolver(projectID), q.load, q.key, q.loadKey)
}

// ForOrg is the person's standing on the org, over the reads this request already made.
func (q *requestReads) ForOrg(ctx context.Context, userID, orgID string) policyctx.Standing {
	return q.standingOf(ctx, userID, orgResolver(orgID), q.load, q.key, q.loadKey)
}

// standing is one person's grants on one resource, read once on first use, narrowed by the policy of the
// request's key when it carries one.
type standing struct {
	fetch     func() (decision.Resource, []iam.Grant, []iam.Grant, error)
	key       keyPolicy
	once      sync.Once
	resource  decision.Resource
	grants    []iam.Grant
	keyGrants []iam.Grant
	err       error
}

// standingOf reads, on first use and under the gate's timeout, the resource the person's standing is about and their
// grants in its org. A resource that did not resolve has no grants; one that could not be read is an error.
func (g *Gate) standingOf(ctx context.Context, userID string, resolve func(context.Context) decision.Resource, load grantReader, key keyPolicy, loadKey keyReader) *standing {
	return &standing{key: key, fetch: func() (decision.Resource, []iam.Grant, []iam.Grant, error) {
		readCtx, cancel := context.WithTimeout(ctx, g.timeout)
		defer cancel()
		resource := resolve(readCtx)
		switch {
		case resource.Unavailable || readCtx.Err() != nil:
			return resource, nil, nil, policyctx.ErrUnreadable
		case resource.Kind == decision.KindUnresolved:
			return resource, nil, nil, nil
		}
		grants, err := load(readCtx, resource.OrgID, userID)
		if err != nil {
			return resource, nil, nil, policyctx.ErrUnreadable
		}
		keyGrants, err := loadKey(readCtx, resource.OrgID)
		if err != nil {
			return resource, nil, nil, policyctx.ErrUnreadable
		}
		return resource, grants, keyGrants, nil
	}}
}

func (s *standing) read() {
	s.once.Do(func() { s.resource, s.grants, s.keyGrants, s.err = s.fetch() })
}

// Member implements policyctx.Standing.
func (s *standing) Member() (bool, error) {
	s.read()
	if s.err != nil {
		return false, s.err
	}
	return s.resource.Kind != decision.KindUnresolved && !s.key.outside(s.resource.OrgID) && decision.Reaches(s.grants, s.resource), nil
}

// May implements policyctx.Standing.
func (s *standing) May(action authz.Action) bool {
	if member, err := s.Member(); err != nil || !member {
		return false
	}
	name := s.resource.Name
	if s.resource.Kind == decision.KindProject {
		var pinned bool
		if name, pinned = decision.ScopedName(s.resource, action); !pinned {
			return false
		}
	}
	if !iam.Decide(s.grants, action, name).Allowed {
		return false
	}
	return !s.key.applies() || iam.Decide(s.keyGrants, action, name).Allowed
}

// Role implements policyctx.Standing.
func (s *standing) Role() string {
	if member, err := s.Member(); err != nil || !member {
		return ""
	}
	if role := iam.ManagedRoleOf(s.grants); role != "" {
		return role
	}
	return policyctx.RoleCustom
}

// Pins implements policyctx.Pinner.
func (s *standing) Pins(action authz.Action) bool {
	s.read()
	if s.err != nil || s.resource.Kind != decision.KindProject {
		return true
	}
	_, pinned := decision.ScopedName(s.resource, action)
	return pinned
}
