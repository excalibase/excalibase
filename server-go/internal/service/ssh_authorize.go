package service

import (
	"context"
	"errors"
	"log"
	"net/netip"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

// The decision made on every SSH tunnel open (EXC-966), from live state and
// never from a cache. It is asked about a key, and judges that key's user
// only: no caller's identity or rights enter it, so a platform admin, or the
// bastion's own service token, opens nothing the key's user could not.

// SSHAuthorizeRequest is what the bastion sends: the key that authenticated,
// the target the client named and the client's address.
type SSHAuthorizeRequest struct {
	KeyID    string
	Host     string
	Port     int
	ClientIP string
}

// SSHKeyState is a registered key as it is now.
type SSHKeyState struct {
	ID          string
	UserID      string
	Fingerprint string
	ExpiresAt   *time.Time
	RevokedAt   *time.Time
}

// SSHUserState is the key's user as they are now. It has no platform role on
// purpose: only membership of the project's org counts.
type SSHUserState struct {
	ID            string
	Active        bool
	EmailVerified bool
	Suspended     bool
	Service       bool
}

// SSHTunnelFacts reads live state. A nil key, user or database means there is
// none; an error means it could not be read, which refuses the open.
type SSHTunnelFacts interface {
	SSHKey(ctx context.Context, keyID string) (*SSHKeyState, error)
	TunnelUser(ctx context.Context, userID string) (*SSHUserState, error)
	Database(ctx context.Context, projectID string) (*domain.DatabaseInstance, error)
	// MemberRole is the user's own role in the database's org, "" for none.
	// It is read for that user alone, with no token and no platform override.
	MemberRole(ctx context.Context, userID string, inst *domain.DatabaseInstance) (string, error)
	OrgSuspended(ctx context.Context, orgID string) (bool, error)
	TunnelSwitch(ctx context.Context, projectID string) (domain.SSHTunnelSwitch, error)
	AllowList(ctx context.Context, projectID string) (domain.DBSourceAllowList, error)
}

// ProjectBans says whether an address is banned from one project's database.
type ProjectBans interface {
	Banned(ctx context.Context, projectID, clientIP string) (bool, error)
}

// NoProjectBans bans nobody. It stands in until the per-project ban list is
// wired; until then a tunnel claims no ban coverage.
type NoProjectBans struct{}

func (NoProjectBans) Banned(context.Context, string, string) (bool, error) { return false, nil }

// SSHAuthorizer decides tunnel opens.
type SSHAuthorizer struct {
	facts    SSHTunnelFacts
	bans     ProjectBans
	dbSuffix string
	now      func() time.Time
	policy   SSHPolicy
	flags    features.Flags
}

// SSHPolicy is the person's policies, for a decision made with no request to carry them.
type SSHPolicy interface {
	// Enforcing is whether the policies decide instead of the role.
	Enforcing(ctx context.Context) bool
	// ProjectAllows is whether the person's policies allow the action on the project, in either spelling of
	// its id. A read that failed is an error, never a no.
	ProjectAllows(ctx context.Context, userID, projectID string, action authz.Action) (bool, error)
}

// WithPolicy makes an open follow the person's policies while they decide. A nil policy leaves the role alone.
func (a *SSHAuthorizer) WithPolicy(policy SSHPolicy) *SSHAuthorizer {
	a.policy = policy
	return a
}

// WithFlags tells the authorizer whether FEATURE_IAMENFORCE is on. With it on and no policy set, every open is
// refused, so a wiring that forgot WithPolicy never falls back to the role.
func (a *SSHAuthorizer) WithFlags(flags features.Flags) *SSHAuthorizer {
	a.flags = flags
	return a
}

// NewSSHAuthorizer refuses to be built without a way to read state or bans:
// a missing check must stop the server, not pass silently.
func NewSSHAuthorizer(facts SSHTunnelFacts, bans ProjectBans, dbSuffix string) (*SSHAuthorizer, error) {
	if facts == nil || bans == nil {
		return nil, errors.New("ssh authorizer: the state reader and the ban list are both required")
	}
	return &SSHAuthorizer{facts: facts, bans: bans, dbSuffix: dbSuffix, now: time.Now}, nil
}

var errNoSSHPolicy = errors.New("policies decide but the authorizer has no policy source")

// sshRefusal is a reason on its way out of a check; "" means the check passed.
type sshRefusal = domain.SSHDenyReason

const sshPassed sshRefusal = ""

// Authorize answers one open. Order matters: who is asking, then what they
// named, then whether they belong to it, and only then anything about the
// project itself, so a non-member reads nothing of a project's state.
func (a *SSHAuthorizer) Authorize(ctx context.Context, req SSHAuthorizeRequest) domain.SSHDecision {
	if _, err := netip.ParseAddr(req.ClientIP); err != nil {
		return domain.SSHDecision{Reason: domain.SSHDenyForbidden}
	}
	key, refusal := a.usableKey(ctx, req.KeyID)
	if refusal != sshPassed {
		return domain.SSHDecision{Reason: refusal}
	}
	inst, refusal := a.memberTarget(ctx, key.UserID, req)
	if refusal != sshPassed {
		return domain.SSHDecision{Reason: refusal}
	}
	forward, ok := domain.SSHForwardFor(inst, req.Port)
	if !ok {
		return domain.SSHDecision{Reason: domain.SSHDenyNoSuchTarget}
	}
	if refusal := a.projectAdmits(ctx, inst, req.ClientIP); refusal != sshPassed {
		return domain.SSHDecision{Reason: refusal}
	}
	return domain.SSHDecision{Allow: true, ProjectID: inst.ProjectID, Engine: forward.Engine, InternalHost: forward.Host,
		InternalPort: forward.Port, KeyID: key.ID, UserID: key.UserID, Fingerprint: key.Fingerprint}
}

// usableKey is the key when it and its user may authenticate right now.
func (a *SSHAuthorizer) usableKey(ctx context.Context, keyID string) (*SSHKeyState, sshRefusal) {
	if keyID == "" {
		return nil, domain.SSHDenyForbidden
	}
	key, err := a.facts.SSHKey(ctx, keyID)
	if err != nil {
		return nil, unreadable("key", err)
	}
	if key == nil || key.ID != keyID || key.UserID == "" || !domain.SSHKeyUsableAt(a.now(), key.ExpiresAt, key.RevokedAt) {
		return nil, domain.SSHDenyForbidden
	}
	user, err := a.facts.TunnelUser(ctx, key.UserID)
	if err != nil {
		return nil, unreadable("user", err)
	}
	if user == nil || user.ID != key.UserID || !user.Active || !user.EmailVerified || user.Suspended || user.Service {
		return nil, domain.SSHDenyForbidden
	}
	return key, sshPassed
}

// memberTarget is the database the request names, when the user is a
// developer or above in its org and that org is serving.
func (a *SSHAuthorizer) memberTarget(ctx context.Context, userID string, req SSHAuthorizeRequest) (*domain.DatabaseInstance, sshRefusal) {
	selector, ok := domain.ResolveSSHTarget(req.Host, req.Port, a.dbSuffix)
	if !ok {
		return nil, domain.SSHDenyNoSuchTarget
	}
	inst, err := a.facts.Database(ctx, selector.ProjectID)
	if err != nil {
		return nil, unreadable("project row", err)
	}
	if inst == nil || inst.ProjectID != selector.ProjectID {
		return nil, domain.SSHDenyNoSuchTarget
	}
	if refusal := a.mayOpen(ctx, userID, inst); refusal != sshPassed {
		return nil, refusal
	}
	suspended, err := a.facts.OrgSuspended(ctx, inst.OrgID)
	if err != nil {
		return nil, unreadable("org", err)
	}
	if suspended {
		return nil, domain.SSHDenyForbidden
	}
	return inst, sshPassed
}

// mayOpen is whether the user may open a tunnel to the database: by their policies while those decide, and by
// the role they hold in its org otherwise.
func (a *SSHAuthorizer) mayOpen(ctx context.Context, userID string, inst *domain.DatabaseInstance) sshRefusal {
	flagOn := a.flags != nil && features.Enabled(ctx, a.flags, features.IAMEnforce)
	if flagOn && a.policy == nil {
		return unreadable("policy", errNoSSHPolicy)
	}
	if a.policy != nil && a.policy.Enforcing(ctx) {
		allowed, err := a.policy.ProjectAllows(ctx, userID, inst.ProjectID, authz.DatabaseOpenSSHTunnel)
		switch {
		case err != nil:
			return unreadable("policy", err)
		case !allowed:
			return domain.SSHDenyForbidden
		}
		return sshPassed
	}
	role, err := a.facts.MemberRole(ctx, userID, inst)
	if err != nil {
		return unreadable("role", err)
	}
	if !mayOpenSSHTunnel(role) {
		return domain.SSHDenyForbidden
	}
	return sshPassed
}

// mayOpenSSHTunnel answers the tunnel action for the role the user holds in
// the project's org.
func mayOpenSSHTunnel(role string) bool {
	return membership.Grants{Role: role}.Holds(authz.DatabaseOpenSSHTunnel)
}

// projectAdmits applies the project's own settings: its switch, its state,
// its allow-list (unless its admin chose to ignore it for tunnels) and bans.
func (a *SSHAuthorizer) projectAdmits(ctx context.Context, inst *domain.DatabaseInstance, clientIP string) sshRefusal {
	tunnel, err := a.facts.TunnelSwitch(ctx, inst.ProjectID)
	if err != nil {
		return unreadable("switch", err)
	}
	if !tunnel.Enabled {
		return domain.SSHDenySwitchOff
	}
	if !domain.IsActive(inst.Status) {
		return domain.SSHDenyProjectNotRunning
	}
	allowList, err := a.facts.AllowList(ctx, inst.ProjectID)
	if err != nil {
		return unreadable("allow-list", err)
	}
	if !tunnel.IgnoresAllowList && !allowList.AdmitsAddress(clientIP) {
		return domain.SSHDenyForbidden
	}
	banned, err := a.bans.Banned(ctx, inst.ProjectID, clientIP)
	if err != nil {
		return unreadable("bans", err)
	}
	if banned {
		return domain.SSHDenyBanned
	}
	return sshPassed
}

// unreadable refuses an open whose state could not be read: fail closed.
func unreadable(what string, err error) sshRefusal {
	log.Printf("ERROR: ssh authorize: read %s: %v", what, err)
	return domain.SSHDenyUnavailable
}
