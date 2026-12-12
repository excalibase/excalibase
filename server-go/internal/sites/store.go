package sites

import (
	"context"
	"time"
)

// Store persists sites and their deploys. Every method is scoped by project
// id, so a caller holding one project's id never reaches another's site.
type Store interface {
	// Create refuses with ErrSiteNameTaken when any project uses the name
	// (it is a hostname), ErrSiteLimitReached past maxSites and, for a server
	// site, ErrServerSiteLimitReached past maxServerSites.
	Create(ctx context.Context, site *Site, maxSites, maxServerSites int) error
	// Get answers nil, no error, when the project holds no such site.
	Get(ctx context.Context, projectID, id string) (*Site, error)
	List(ctx context.Context, projectID string) ([]*Site, error)
	// ListSites answers every project's sites of any kind, for taking those of a suspended owner off the router.
	ListSites(ctx context.Context) ([]*Site, error)
	// ListServerSites answers every project's server-rendered sites, for routing them on or off as a whole.
	ListServerSites(ctx context.Context) ([]*Site, error)
	// RuntimeVars and SetRuntimeVars keep a server site's plain variables; the whole set is replaced.
	RuntimeVars(ctx context.Context, projectID, id string) (map[string]string, error)
	SetRuntimeVars(ctx context.Context, projectID, id string, vars map[string]string) error
	// SetRuntimeVar and DeleteRuntimeVar change one variable in a single statement, so two editors on
	// different names both keep their change. A new name past limit answers ErrRuntimeVarLimit.
	SetRuntimeVar(ctx context.Context, projectID, id, name, value string, limit int) error
	DeleteRuntimeVar(ctx context.Context, projectID, id, name string) error
	// ServerVisibleSecrets is the project's list of secrets its server sites are bound with; the whole list is replaced.
	ServerVisibleSecrets(ctx context.Context, projectID string) ([]string, error)
	SetServerVisibleSecrets(ctx context.Context, projectID string, names []string, actor string) error
	UpdateSettings(ctx context.Context, projectID, id string, spaFallback bool) (*Site, error)
	// Delete removes the site and its deploy history while lease still holds it.
	Delete(ctx context.Context, projectID, id, lease string) error
	// ClaimDeploy takes the site's lease under a token of the caller's until
	// the given time, refusing with ErrSiteBusy while another unexpired lease holds it.
	ClaimDeploy(ctx context.Context, projectID, id, lease string, until time.Time) error
	// ReleaseDeploy drops the lease if lease still holds it; a site already deleted is not an error.
	ReleaseDeploy(ctx context.Context, projectID, id, lease string) error
	// MarkCorsClaimed records that the site's origin was offered to the project's CORS list.
	MarkCorsClaimed(ctx context.Context, projectID, id string) error
	CreateDeploy(ctx context.Context, deploy *Deploy) error
	// FinishDeploy records the outcome; a succeeded deploy becomes the site's
	// live one in the same write, refused with ErrLeaseLost once lease no longer holds the site.
	FinishDeploy(ctx context.Context, deploy *Deploy, lease string) error
	// SetLive points the site at an earlier deploy while lease holds the site.
	SetLive(ctx context.Context, projectID, siteID, deployID, lease string) error
	// GetDeploy answers nil, no error, when the site holds no such deploy.
	GetDeploy(ctx context.Context, projectID, siteID, id string) (*Deploy, error)
	// ListDeploys answers the newest first, at most limit.
	ListDeploys(ctx context.Context, projectID, siteID string, limit int) ([]*Deploy, error)
	// TakeDeploySlot records one deploy attempt for the project at now unless
	// max attempts already fall in the window before it; then it answers how
	// long until the oldest of them leaves the window. Atomic across replicas.
	TakeDeploySlot(ctx context.Context, projectID string, now time.Time, window time.Duration, max int) (time.Duration, error)
	// ReturnDeploySlot forgets one attempt TakeDeploySlot recorded at that instant.
	ReturnDeploySlot(ctx context.Context, projectID string, at time.Time) error
	// CreateDeployToken refuses with ErrDeployTokenLimitReached past maxPerSite,
	// and with ErrSiteNotFound when the project holds no such site.
	CreateDeployToken(ctx context.Context, token *DeployToken, maxPerSite int) error
	ListDeployTokens(ctx context.Context, projectID, siteID string) ([]*DeployToken, error)
	// DeleteDeployToken refuses with ErrDeployTokenNotFound when the site holds no such token.
	DeleteDeployToken(ctx context.Context, projectID, siteID, id string) error
	// FindDeployToken answers nil, no error, when no token has that hash.
	FindDeployToken(ctx context.Context, hash string) (*DeployToken, error)
	TouchDeployToken(ctx context.Context, id string, at time.Time) error
}
