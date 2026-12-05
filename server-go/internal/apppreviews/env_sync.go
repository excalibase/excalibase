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
	Update(app *apphost.App, expectedVersion int) error
}

var errNotThisParentsPreview = errors.New("the app is not a preview of that app")

// EnvSyncer gives a preview app its variables just before each deploy: exactly the set the Admin named, with
// secret values copied to the preview app's own vault entries. It either applies all of it or fails the deploy.
type EnvSyncer struct {
	vars  VariablesSource
	vault EnvVault
	apps  EnvApps
}

func NewEnvSyncer(vars VariablesSource, vault EnvVault, apps EnvApps) *EnvSyncer {
	return &EnvSyncer{vars: vars, vault: vault, apps: apps}
}

// Sync makes preview's environment what parent's variable set says now.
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
	if err := s.copySecrets(built.Copies); err != nil {
		return err
	}
	if err := s.forgetStale(preview, built.Env); err != nil {
		return err
	}
	if reflect.DeepEqual(preview.Env, built.Env) {
		return nil
	}
	next := *preview
	next.Env = built.Env
	if err := s.apps.Update(&next, preview.Version); err != nil {
		return fmt.Errorf("give the preview its variables: %w", err)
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
