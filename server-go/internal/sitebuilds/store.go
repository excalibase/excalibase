package sitebuilds

import (
	"context"
	"errors"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/gitprovider"
)

// ErrLeaseLost is a build another replica declared lost and finished.
var ErrLeaseLost = errors.New("the build's lease lapsed and it was finished elsewhere")

// SignIn is a git-host sign-in in flight, bound to the user and site it started from.
type SignIn struct {
	UserID    string
	ProjectID string
	SiteID    string
	// AppID is set instead of SiteID when the sign-in started from an app.
	AppID string
	// BrowserHash is the hashed key the starting browser holds.
	BrowserHash string
}

// Store persists connections, the build queue of sites and apps, sign-ins and grants. Every
// site- or app-scoped method takes the project id, so one project never reaches another's.
type Store interface {
	// GetConnection answers nil, no error, for a site with none.
	GetConnection(ctx context.Context, projectID, siteID string) (*Connection, error)
	// SaveConnection creates or replaces it; ErrSiteNotFound when the project holds no such site.
	SaveConnection(ctx context.Context, connection *Connection) error
	DeleteConnection(ctx context.Context, projectID, siteID string) error
	ConnectionsForPush(ctx context.Context, provider string, installationID, repositoryID int64, branch string) ([]*Connection, error)
	// ConnectionsForRepository answers every site connected to the repository, whatever its branch.
	ConnectionsForRepository(ctx context.Context, provider string, installationID, repositoryID int64) ([]*Connection, error)
	// ConnectionsForInstallation answers the sites connected through the installation, to the given
	// repositories only when any are named.
	ConnectionsForInstallation(ctx context.Context, provider string, installationID int64, repositoryIDs []int64) ([]*Connection, error)
	// SavePreviewMode and SavePreviewAccess each write only their own keys of the connection's previews,
	// so a developer's mode and an Admin's opt-ins saved at once never undo each other; ErrNotConnected
	// when the site has no connection.
	SavePreviewMode(ctx context.Context, projectID, siteID, mode string) error
	SavePreviewAccess(ctx context.Context, projectID, siteID string, access PreviewAccess) error
	// ForgetInstallation drops connections through an installation, or only those to the given repositories.
	ForgetInstallation(ctx context.Context, provider string, installationID int64, repositoryIDs []int64) (int, error)

	// PreviewDeploysWaiting answers the finished app preview builds, finished before the given time, whose preview still
	// builds that commit: the deploys a restart cut the wait on (EXC-660).
	PreviewDeploysWaiting(ctx context.Context, finishedBefore time.Time) ([]*Build, error)

	// GetAppConnection answers nil, no error, for an app with none.
	GetAppConnection(ctx context.Context, projectID, appID string) (*AppConnection, error)
	// SaveAppConnection creates or replaces it; apphost.ErrAppNotFound when the project holds no such app.
	SaveAppConnection(ctx context.Context, connection *AppConnection) error
	DeleteAppConnection(ctx context.Context, projectID, appID string) error
	// SaveAppPreviewMode and SaveAppPreviewAccess each write only their own keys, as for a site; ErrNotConnected
	// when the app has no connection.
	SaveAppPreviewMode(ctx context.Context, projectID, appID, mode string) error
	SaveAppPreviewAccess(ctx context.Context, projectID, appID string, access PreviewAccess) error
	// SaveAppPreviewVariables replaces the app's preview variable set and nothing else of its previews.
	SaveAppPreviewVariables(ctx context.Context, projectID, appID string, variables []apphost.PreviewVariable) error
	// SaveAppPreviewDatabase writes whether the app's previews may read the project's database, and nothing else.
	SaveAppPreviewDatabase(ctx context.Context, projectID, appID string, read bool) error
	// AppConnectionsForInstallation answers the apps connected through the installation, to the given
	// repositories only when any are named.
	AppConnectionsForInstallation(ctx context.Context, provider string, installationID int64, repositoryIDs []int64) ([]*AppConnection, error)
	// AppConnectionsForRepository answers every app connected to the repository, whatever its branch.
	AppConnectionsForRepository(ctx context.Context, provider string, installationID, repositoryID int64) ([]*AppConnection, error)
	AppConnectionsForPush(ctx context.Context, provider string, installationID, repositoryID int64, branch string) ([]*AppConnection, error)

	// CancelBuilds stops the target's queued and running builds.
	CancelBuilds(ctx context.Context, target Target, reason string) error
	DeactivateConnection(ctx context.Context, target Target, reason string) error
	// RenameRepository records a repository's current owner/name, read by its id.
	RenameRepository(ctx context.Context, target Target, repositoryID int64, fullName string) error

	SaveSignIn(ctx context.Context, stateHash string, signIn SignIn, expires time.Time) error
	// TakeSignIn answers the sign-in once, while unexpired; ErrStateInvalid otherwise.
	TakeSignIn(ctx context.Context, stateHash string, now time.Time) (SignIn, error)
	// DeliverySeen reports a webhook delivery handled in the last days; RecordDelivery notes one.
	DeliverySeen(ctx context.Context, provider, deliveryID string) (bool, error)
	RecordDelivery(ctx context.Context, provider, deliveryID string, now time.Time) error
	// DeliveryQueued reports a build of the target already made from the delivery.
	DeliveryQueued(ctx context.Context, target Target, deliveryID string) (bool, error)
	// RequeueBuild hands a build this holder is running back to the queue, or cancels it when a newer one waits.
	RequeueBuild(ctx context.Context, buildID, holder string) error
	// RetryBuildLater sends a build this holder is running to the back of the queue for delay, counting the requeue,
	// or cancels it when a newer one waits; ErrLeaseLost when the holder no longer runs it.
	RetryBuildLater(ctx context.Context, buildID, holder string, delay time.Duration, reason string) error
	ReplaceGrants(ctx context.Context, userID, provider string, access []gitprovider.Access, verifiedAt time.Time) error
	// Grants answers what the user's sign-in since then showed them.
	Grants(ctx context.Context, userID, provider string, since time.Time) ([]gitprovider.Access, error)

	// Enqueue cancels the target's queued builds as superseded and queues this one,
	// or records it as it is when it was refused before queueing (FAILED).
	// A delivery already recorded for the target answers false. An app build takes one of the
	// project's app builds per hour in the same transaction, after the delivery check, via overCap.
	Enqueue(ctx context.Context, build *Build, keep int) (bool, error)
	// ClaimNext takes the oldest queued build of the given kinds that fits the slots (running builds
	// of every kind count), its project's cap for that kind, and one running build per site or app and scope;
	// a site's previews count against PreviewsRunningPerProject instead of the plan's concurrency.
	ClaimNext(ctx context.Context, slots int, holder string, leaseUntil time.Time, kinds []string) (*Build, error)
	ExtendLease(ctx context.Context, buildID, holder string, until time.Time) error
	SaveLog(ctx context.Context, buildID, holder, log string) error
	FinishBuild(ctx context.Context, build *Build, holder string) error
	// CancelQueued cancels every queued build of the kind, answering how many.
	CancelQueued(ctx context.Context, kind, reason string) (int, error)
	// ExpireLostBuilds fails running builds whose lease lapsed.
	ExpireLostBuilds(ctx context.Context, now time.Time, reason string) ([]LostBuild, error)
	ListBuilds(ctx context.Context, target Target, limit int) ([]*Build, error)
	// GetBuild answers nil, no error, for a build the target does not hold.
	GetBuild(ctx context.Context, target Target, id string) (*Build, error)

	// VisibleSecrets is the one project-wide list builds of both kinds read.
	VisibleSecrets(ctx context.Context, projectID string) ([]string, error)
	SetVisibleSecrets(ctx context.Context, projectID string, names []string, actor string) error
}
