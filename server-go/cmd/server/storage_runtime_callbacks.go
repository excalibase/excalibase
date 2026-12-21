package main

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// wireStorageRuntimeCallbacks gives /internal/storage/* the runtime secret and
// the guard that refuses a project that may not run, as invoke does (EXC-1050).
func wireStorageRuntimeCallbacks(h *handler.StorageHandler, cfg config.AppConfig, store storage.InstanceStore, sqlStore storage.PlatformStore) {
	h.SetRuntimeSecret(cfg.DenoRuntimeSecret)
	h.SetOrgGuard(newOrgGuard(cfg.ProvisioningReplicas, store, sqlStore))
}
