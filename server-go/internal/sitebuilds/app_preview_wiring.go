package sitebuilds

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// PreviewVault is the part of the vault preview secrets need (vaultclient.VaultClient).
type PreviewVault interface {
	Put(path string, data map[string]string) error
	Delete(path string) error
}

// VaultPreviewSecrets keeps the values of own preview secrets in the vault.
type VaultPreviewSecrets struct{ vault PreviewVault }

func NewVaultPreviewSecrets(vault PreviewVault) *VaultPreviewSecrets {
	return &VaultPreviewSecrets{vault: vault}
}

func (v *VaultPreviewSecrets) PutPreviewSecret(ref apphost.SecretRef, value string) error {
	if err := v.vault.Put(ref.Path, map[string]string{ref.Key: value}); err != nil {
		return fmt.Errorf("vault write %s: %w", ref.Path, err)
	}
	return nil
}

func (v *VaultPreviewSecrets) DeletePreviewSecret(ref apphost.SecretRef) error {
	if err := v.vault.Delete(ref.Path); err != nil {
		return fmt.Errorf("vault delete %s: %w", ref.Path, err)
	}
	return nil
}

// PreviewVariables answers an app's preview variable set from its connection (apppreviews.VariablesSource).
type PreviewVariables struct{ store Store }

func NewPreviewVariables(store Store) *PreviewVariables { return &PreviewVariables{store: store} }

// PreviewDatabaseRead answers whether the app's Admin let its previews read the project's database
// (apppreviews.DatabaseSetting). An app with no connection has none.
func (p *PreviewVariables) PreviewDatabaseRead(ctx context.Context, projectID, appID string) (bool, error) {
	connection, err := p.store.GetAppConnection(ctx, projectID, appID)
	if err != nil || connection == nil {
		return false, err
	}
	return connection.Previews.DatabaseRead, nil
}

func (p *PreviewVariables) PreviewVariables(ctx context.Context, projectID, appID string) ([]apphost.PreviewVariable, error) {
	connection, err := p.store.GetAppConnection(ctx, projectID, appID)
	if err != nil || connection == nil {
		return nil, err
	}
	return connection.Previews.Variables, nil
}
