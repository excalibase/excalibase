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
// the store's inner lock pool, never the main one. A store without it keeps
// the in-process locks, which is right for one replica.
func shareReplicaLocks(store any, budget *storagebudget.Budget) {
	lock := innerLockOf(store)
	if lock == nil {
		return
	}
	edgefn.ShareSecretsLock(lock)
	budget.ShareLock(lock)
}

// shareHostMySQLRunLock does the same for a single host's MySQL backup and
// restore runs, which one project must not have two of at once.
func shareHostMySQLRunLock(adapter *service.HostMySQLBackupAdapter, store any) {
	if lock := innerLockOf(store); adapter != nil && lock != nil {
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

// functionCallsPerSecond is the platform's own ceiling on one project's function calls.
const functionCallsPerSecond = 100

// shareOfLimit is one replica's part of a limit that protects the platform or
// other customers, so two replicas together allow what one did (EXC-916).
func shareOfLimit(limit, replicas int) int {
	return max(1, limit/max(1, replicas))
}
