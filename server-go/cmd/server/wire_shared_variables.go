package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/sharedvars"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// newSharedVariablesHandler serves a project's shared variables out of the vault the app secrets use.
// With no vault it still mounts and answers 503, never an empty list that reads as "none".
func newSharedVariablesHandler(sqlStore any, vc vaultclient.VaultClient, serving sharedvars.Serving) *handler.SharedVariablesHandler {
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	if vc == nil {
		return handler.NewSharedVariablesHandler(nil, audit)
	}
	return handler.NewSharedVariablesHandler(sharedvars.New(vc, serving), audit)
}

// projectServing is the check the store makes once it holds the project's secrets lock: the project's
// row is still there and no teardown owns it.
func projectServing(instances storage.InstanceStore) sharedvars.Serving {
	return func(projectID string) (bool, error) {
		inst, err := instances.FindByProjectID(projectID)
		if err != nil {
			return false, err
		}
		return inst != nil && !domain.IsNotServable(inst.Status), nil
	}
}
