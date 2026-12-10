package apppreviews

import (
	"context"
	"errors"
	"fmt"
	"path"
	"reflect"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// VariablesSource answers the variable set an app's previews run with.
type VariablesSource interface {
	PreviewVariables(ctx context.Context, projectID, appID string) ([]apphost.PreviewVariable, error)
}

// EnvVault is the part of the vault a preview's environment needs (vaultclient.VaultClient).
type EnvVault interface {
	Get(path string) (map[string]string, error)
	Put(path string, data map[string]string) error
	Delete(path string) error
}

// EnvApps writes a preview app's record (apphost.Store).
type EnvApps interface {
	Get(projectID, id string) (*apphost.App, error)
	Update(app *apphost.App, expectedVersion int) error
}

var errPreviewRemovedDuringDeploy = errors.New("the preview was removed while it was being deployed")

var errNotThisParentsPreview = errors.New("the app is not a preview of that app")

// EnvSyncer gives a preview app its variables just before each deploy: exactly the set the Admin named, with
// secret values copied to the preview app's own vault entries. It either applies all of it or fails the deploy.
type EnvSyncer struct {
	vars  VariablesSource
	vault EnvVault
	apps  EnvApps
	// database and setting give a preview a read-only login when the Admin allowed it; nil gives none.
	database DatabaseAccess
	setting  DatabaseSetting
	// network takes a running preview's reach to the database when its login goes; nil leaves that to the next deploy.
	network DatabaseNetwork
}

func NewEnvSyncer(vars VariablesSource, vault EnvVault, apps EnvApps) *EnvSyncer {
	return &EnvSyncer{vars: vars, vault: vault, apps: apps}
}

// Sync makes preview's environment what parent's variable set says now, and gives it, or takes from it, a login
// to the project's database as the Admin's opt-in says.
func (s *EnvSyncer) Sync(ctx context.Context, parent, preview *apphost.App) error {
	if preview.PreviewOf != parent.ID || preview.ProjectID != parent.ProjectID {
		return errNotThisParentsPreview
	}
	set, err := s.vars.PreviewVariables(ctx, parent.ProjectID, parent.ID)
	if err != nil {
		return fmt.Errorf("read the preview variables: %w", err)
	}
	built, err := apphost.PreviewEnv(parent, preview.ID, set)
	if err != nil {
		return err
	}
	reads, err := s.readsDatabase(ctx, parent, set)
	if err != nil {
		return err
	}
	if err := s.copySecrets(built.Copies); err != nil {
		return err
	}
	env, reads, err := s.settleDatabase(ctx, parent, preview, built.Env, reads)
	if err != nil {
		return err
	}
	if err := s.forgetStale(preview, env); err != nil {
		return err
	}
	if reflect.DeepEqual(preview.Env, env) && preview.PreviewDatabase == reads {
		return nil
	}
	next := *preview
	next.Env, next.PreviewDatabase = env, reads
	if err := s.apps.Update(&next, preview.Version); err != nil {
		return fmt.Errorf("give the preview its variables: %w", err)
	}
	return s.recheckAfterSave(ctx, parent, preview, reads)
}

// settleDatabase gives the preview its login or takes it back, and answers the environment and whether the preview
// reads the database. A login made is checked once it exists: an Admin who turned the setting off, or a removal, may
// have run since the setting was read, and neither could drop a login that was not there yet.
func (s *EnvSyncer) settleDatabase(ctx context.Context, parent, preview *apphost.App, env []apphost.EnvVar, reads bool) ([]apphost.EnvVar, bool, error) {
	if !reads {
		return env, false, s.revokeDatabase(ctx, preview)
	}
	login, err := s.grantDatabase(ctx, parent, preview)
	if err != nil {
		return nil, false, err
	}
	stillReads, err := s.stillReads(ctx, parent, preview)
	if err != nil {
		return nil, false, errors.Join(err, s.dropLogin(ctx, preview))
	}
	if !stillReads {
		return env, false, errors.Join(s.dropLogin(ctx, preview), s.vault.Delete(login.Secret.Path))
	}
	return append(env, login), true, nil
}

// stillReads is whether the preview's app exists and the setting is still on, after the login was made.
func (s *EnvSyncer) stillReads(ctx context.Context, parent, preview *apphost.App) (bool, error) {
	current, err := s.apps.Get(preview.ProjectID, preview.ID)
	if err != nil {
		return false, fmt.Errorf("read the preview: %w", err)
	}
	if current == nil || current.PreviewOf != parent.ID {
		return false, errPreviewRemovedDuringDeploy
	}
	reads, err := s.setting.PreviewDatabaseRead(ctx, parent.ProjectID, parent.ID)
	if err != nil {
		return false, fmt.Errorf("read the preview database setting: %w", err)
	}
	return reads, nil
}

// recheckAfterSave cleans the record just saved when the setting went off while it was saved: the Admin's withdrawal
// had already run and found no flag to clear.
func (s *EnvSyncer) recheckAfterSave(ctx context.Context, parent, preview *apphost.App, reads bool) error {
	if !reads {
		return nil
	}
	stillReads, err := s.stillReads(ctx, parent, preview)
	if err != nil {
		return errors.Join(err, s.dropLogin(ctx, preview))
	}
	if stillReads {
		return nil
	}
	saved, err := s.apps.Get(preview.ProjectID, preview.ID)
	if err != nil || saved == nil {
		return errors.Join(err, s.dropLogin(ctx, preview))
	}
	return s.ForgetDatabase(ctx, saved)
}

// dropLogin drops the preview's login whether or not its record says it has one.
func (s *EnvSyncer) dropLogin(ctx context.Context, preview *apphost.App) error {
	if err := s.database.Revoke(ctx, preview.ProjectID, apphost.PreviewIDOf(preview.ID)); err != nil {
		return fmt.Errorf("take the preview's database login back: %w", err)
	}
	return nil
}

// copySecrets moves each secret's value to the preview's own entry; a value that is not there is an error that
// names the variable, never its value.
func (s *EnvSyncer) copySecrets(copies []apphost.SecretCopy) error {
	for _, copied := range copies {
		name := path.Base(copied.To.Path)
		data, err := s.vault.Get(copied.From.Path)
		if err != nil {
			return fmt.Errorf("read the value of preview variable %s: %w", name, err)
		}
		value, ok := data[copied.From.Key]
		if !ok || value == "" {
			return fmt.Errorf("preview variable %s has no value to copy: set it again", name)
		}
		if err := s.vault.Put(copied.To.Path, map[string]string{copied.To.Key: value}); err != nil {
			return fmt.Errorf("keep the value of preview variable %s: %w", name, err)
		}
	}
	return nil
}

// forgetStale deletes the preview's secret entries of variables the set no longer holds.
func (s *EnvSyncer) forgetStale(preview *apphost.App, next []apphost.EnvVar) error {
	keep := make(map[string]bool, len(next))
	for _, variable := range next {
		keep[variable.Name] = true
	}
	for _, old := range preview.Env {
		if old.Kind != apphost.KindSecret || old.Secret == nil || keep[old.Name] {
			continue
		}
		if err := s.vault.Delete(old.Secret.Path); err != nil {
			return fmt.Errorf("forget the value of preview variable %s: %w", old.Name, err)
		}
	}
	return nil
}
