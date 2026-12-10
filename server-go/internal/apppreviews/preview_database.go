package apppreviews

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// A preview that may read the project's database (EXC-660) has a read-only login of its own: made when the preview
// deploys, dropped when the setting goes off or the preview is removed. The Admin's opt-in is the app's setting.

const (
	listProjectsFailure = "app previews: list the projects holding previews: %v"
	listPreviewsFailure = "app previews: list the previews of project %s: %v"
)

// ErrDatabaseUnreachable is a project whose database is not running: a login cannot be made or dropped now, and one that is
// to be dropped stays pending.
var ErrDatabaseUnreachable = errors.New("the project's database is not running")

// DatabaseRefusal is a reason a project's database cannot give a preview a login that the person can act on.
type DatabaseRefusal struct{ Reason string }

func (e *DatabaseRefusal) Error() string { return e.Reason }

// ErrDatabaseVariableClash is a preview variable that holds the name the database login is given under.
var ErrDatabaseVariableClash = errors.New("a preview variable has the name the database login is given under")

// DatabaseAccess is the project's database as a preview reads it (service.PreviewDatabase).
type DatabaseAccess interface {
	// Supported says why the project's database cannot give a preview a read-only login, or answers nil.
	Supported(ctx context.Context, projectID string) error
	// Grant makes the login of the preview with that id and answers the connection URL it uses.
	Grant(ctx context.Context, projectID, previewID string) (string, error)
	// Revoke drops the login; one that is not there is the goal met. ErrDatabaseUnreachable when the database is down.
	Revoke(ctx context.Context, projectID, previewID string) error
}

// DatabaseSetting answers whether an app's Admin let its previews read the project's database.
type DatabaseSetting interface {
	PreviewDatabaseRead(ctx context.Context, projectID, appID string) (bool, error)
}

// DatabaseNetwork takes a running preview off the network that reaches the project's database (service.AppDeployService).
type DatabaseNetwork interface {
	WithdrawPreviewDatabase(ctx context.Context, projectID string, preview *apphost.App) error
}

// WithNetwork has the syncer take a running preview's network reach to the database when the login goes.
func (s *EnvSyncer) WithNetwork(network DatabaseNetwork) *EnvSyncer {
	s.network = network
	return s
}

// WithDatabase lets the syncer give previews a read-only login by the app's setting.
func (s *EnvSyncer) WithDatabase(access DatabaseAccess, setting DatabaseSetting) *EnvSyncer {
	s.database, s.setting = access, setting
	return s
}

// readsDatabase is whether the preview gets a login now. A variable named like the login's is refused, so the
// Admin's own is never replaced behind their back.
func (s *EnvSyncer) readsDatabase(ctx context.Context, parent *apphost.App, set []apphost.PreviewVariable) (bool, error) {
	if s.database == nil || s.setting == nil {
		return false, nil
	}
	reads, err := s.setting.PreviewDatabaseRead(ctx, parent.ProjectID, parent.ID)
	if err != nil {
		return false, fmt.Errorf("read the preview database setting: %w", err)
	}
	if !reads {
		return false, nil
	}
	for _, variable := range set {
		if variable.Name == apphost.PreviewDatabaseEnvName {
			return false, fmt.Errorf("%w: remove %s from the preview variables or turn off database access", ErrDatabaseVariableClash, apphost.PreviewDatabaseEnvName)
		}
	}
	return true, nil
}

// grantDatabase makes the preview's login and files its URL in the preview's own vault entry.
func (s *EnvSyncer) grantDatabase(ctx context.Context, parent, preview *apphost.App) (apphost.EnvVar, error) {
	address, err := s.database.Grant(ctx, parent.ProjectID, apphost.PreviewIDOf(preview.ID))
	if err != nil {
		return apphost.EnvVar{}, fmt.Errorf("give the preview its read-only database login: %w", err)
	}
	ref := apphost.AppSecretRef(parent.ProjectID, preview.ID, apphost.PreviewDatabaseEnvName)
	if err := s.vault.Put(ref.Path, map[string]string{ref.Key: address}); err != nil {
		return apphost.EnvVar{}, fmt.Errorf("keep the preview's database login: %w", err)
	}
	return apphost.EnvVar{Name: apphost.PreviewDatabaseEnvName, Kind: apphost.KindSecret, Secret: &ref}, nil
}

// revokeDatabase drops the login of a preview that had one. A database that is not running cannot drop it, and that
// is a failure like any other: the login would outlive the record that remembers it.
func (s *EnvSyncer) revokeDatabase(ctx context.Context, preview *apphost.App) error {
	if s.database == nil || !preview.PreviewDatabase {
		return nil
	}
	return s.dropLogin(ctx, preview)
}

// ForgetDatabase takes the login from a running preview now: the preview leaves the database's network first, and
// whether or not the database answers, then the login is dropped, its URL leaves the preview's record and vault, and
// the preview no longer counts as reading the database. A step that fails leaves the record saying the preview reads,
// which is what lets the sweep finish it.
func (s *EnvSyncer) ForgetDatabase(ctx context.Context, preview *apphost.App) error {
	if s.database == nil || !preview.PreviewDatabase {
		return nil
	}
	var networkErr error
	if s.network != nil {
		if err := s.network.WithdrawPreviewDatabase(ctx, preview.ProjectID, preview); err != nil {
			networkErr = fmt.Errorf("take the preview off the database's network: %w", err)
		}
	}
	if err := errors.Join(networkErr, s.revokeDatabase(ctx, preview)); err != nil {
		return err
	}
	next := *preview
	next.PreviewDatabase = false
	next.Env = make([]apphost.EnvVar, 0, len(preview.Env))
	for _, variable := range preview.Env {
		if variable.Name != apphost.PreviewDatabaseEnvName {
			next.Env = append(next.Env, variable)
		}
	}
	if err := s.forgetStale(preview, next.Env); err != nil {
		return err
	}
	if err := s.apps.Update(&next, preview.Version); err != nil {
		return fmt.Errorf("take the database login from the preview: %w", err)
	}
	return nil
}

// DatabaseForgetter takes the database login from a running preview's record (EnvSyncer).
type DatabaseForgetter interface {
	ForgetDatabase(ctx context.Context, preview *apphost.App) error
}

// revokeDatabase drops the preview's login. A database that is not running is a failure, not a login gone: the
// removal keeps its row, and the sweep drops the login once the database runs again.
func (s *Service) revokeDatabase(ctx context.Context, preview *Preview) error {
	if s.options.Database == nil {
		return nil
	}
	if err := s.options.Database.Revoke(ctx, preview.ProjectID, preview.ID); err != nil {
		return fmt.Errorf("drop the preview's database login: %w", err)
	}
	return nil
}

// WithdrawDatabaseAccess takes the database login from every preview of the app now, as an Admin turning the setting
// off expects; the previews stay served. Every one is tried, and a failure is told.
func (s *Service) WithdrawDatabaseAccess(ctx context.Context, projectID, appID string) error {
	if s.options.Database == nil {
		return nil
	}
	previews, err := s.store.List(ctx, projectID, appID)
	if err != nil {
		return err
	}
	var failures []error
	for _, preview := range previews {
		failures = append(failures, s.withdrawDatabaseFrom(ctx, projectID, appID, preview))
	}
	return errors.Join(failures...)
}

// withdrawDatabaseFrom takes the preview's network and login, and clears its record of them when it has one. A
// preview with no record is still asked to drop a login by its id: the grant may have run before the record changed.
func (s *Service) withdrawDatabaseFrom(ctx context.Context, projectID, appID string, preview *Preview) error {
	sibling, err := s.apps.Get(projectID, preview.PreviewAppID())
	if err != nil {
		return err
	}
	if sibling != nil && sibling.PreviewOf == appID && sibling.PreviewDatabase && s.options.Forget != nil {
		return s.options.Forget.ForgetDatabase(ctx, sibling)
	}
	return s.revokeDatabase(ctx, preview)
}

// sweepLogins finishes the login work a stopped database or a turn-off left, the removals' logins first.
func (s *Service) sweepLogins(ctx context.Context) SweepReport {
	report := s.sweepRemovingLogins(ctx)
	report.merge(s.sweepWithdrawnLogins(ctx))
	return report
}

// sweepRemovingLogins drops the login of every preview being removed, without waiting out the removal's grace: a
// login that waited on a stopped database must not sign in once the database runs. A database that is down waits.
func (s *Service) sweepRemovingLogins(ctx context.Context) SweepReport {
	var report SweepReport
	if s.options.Database == nil {
		return report
	}
	projects, err := s.store.Projects(ctx)
	if err != nil {
		log.Printf(listProjectsFailure, err)
		report.Failed++
		return report
	}
	for _, projectID := range projects {
		if ctx.Err() != nil {
			break
		}
		report.merge(s.dropRemovingLoginsIn(ctx, projectID))
	}
	return report
}

func (s *Service) dropRemovingLoginsIn(ctx context.Context, projectID string) SweepReport {
	var report SweepReport
	previews, err := s.store.ListProject(ctx, projectID)
	if err != nil {
		log.Printf(listPreviewsFailure, projectID, err)
		report.Failed++
		return report
	}
	for _, preview := range previews {
		if preview.Status != StatusRemoving {
			continue
		}
		err := s.options.Database.Revoke(ctx, projectID, preview.ID)
		if err != nil && !errors.Is(err, ErrDatabaseUnreachable) {
			log.Printf("app previews: drop the login of preview %s: %v", preview.ID, err)
			report.Failed++
		}
	}
	return report
}

// sweepWithdrawnLogins finishes what an Admin's turn-off began while the database was down: a preview that still
// records a login while its app's setting is off loses its network and login now.
func (s *Service) sweepWithdrawnLogins(ctx context.Context) SweepReport {
	var report SweepReport
	if s.options.Database == nil || s.options.Setting == nil || s.options.Forget == nil {
		return report
	}
	projects, err := s.store.Projects(ctx)
	if err != nil {
		log.Printf(listProjectsFailure, err)
		report.Failed++
		return report
	}
	for _, projectID := range projects {
		if ctx.Err() != nil {
			break
		}
		report.merge(s.withdrawLoginsInProject(ctx, projectID))
	}
	return report
}

func (s *Service) withdrawLoginsInProject(ctx context.Context, projectID string) SweepReport {
	var report SweepReport
	previews, err := s.store.ListProject(ctx, projectID)
	if err != nil {
		log.Printf(listPreviewsFailure, projectID, err)
		report.Failed++
		return report
	}
	for _, preview := range previews {
		if preview.Status == StatusRemoving {
			continue // its removal drops the login
		}
		if err := s.withdrawIfOff(ctx, preview); err != nil {
			if !errors.Is(err, ErrDatabaseUnreachable) {
				log.Printf("app previews: take the database login from preview %s: %v", preview.ID, err)
				report.Failed++
			}
		}
	}
	return report
}

func (s *Service) withdrawIfOff(ctx context.Context, preview *Preview) error {
	sibling, err := s.apps.Get(preview.ProjectID, preview.PreviewAppID())
	if err != nil || sibling == nil || sibling.PreviewOf != preview.AppID || !sibling.PreviewDatabase {
		return err
	}
	reads, err := s.options.Setting.PreviewDatabaseRead(ctx, preview.ProjectID, preview.AppID)
	if err != nil || reads {
		return err
	}
	return s.options.Forget.ForgetDatabase(ctx, sibling)
}

// DatabaseSupported says why the project's database cannot give a preview a login, or answers nil. Without a database
// wired no preview may have one.
func (s *Service) DatabaseSupported(ctx context.Context, projectID string) error {
	if s.options.Database == nil {
		return &DatabaseRefusal{Reason: "this install cannot give a preview access to the database"}
	}
	return s.options.Database.Supported(ctx, projectID)
}
