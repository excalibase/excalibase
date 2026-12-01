package main

import (
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// shareReplicaLocks makes the locks that were held in this process alone hold
// across every provisioning replica on the platform database (EXC-914): the
// function-secrets lock and the storage budget's check-then-allocate. Both take
// the store's lifecycle lock pool, never the main one. A store without it keeps
// the in-process locks, which is right for one replica.
func shareReplicaLocks(store any, budget *storagebudget.Budget) {
	lock := lifecycleLockOf(store)
	if lock == nil {
		return
	}
	edgefn.ShareSecretsLock(lock)
	budget.ShareLock(lock)
}

// shareHostMySQLRunLock does the same for a single host's MySQL backup and
// restore runs, which one project must not have two of at once.
func shareHostMySQLRunLock(adapter *service.HostMySQLBackupAdapter, store any) {
	if lock := lifecycleLockOf(store); adapter != nil && lock != nil {
		adapter.SetRunLock(lock)
	}
}

// mcpConfirmStoreOf is the platform store's confirmation-token table, nil for a
// store without one (the tokens then stay in this process).
func mcpConfirmStoreOf(store any) storage.MCPConfirmStore {
	if tokens, ok := store.(storage.MCPConfirmStore); ok {
		return tokens
	}
	return nil
}
