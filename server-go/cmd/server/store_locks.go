package main

import "github.com/excalibase/provisioning-poc/internal/storage"

// lifecycleLockOf is the store's lifecycle lock source (a pool of its own), nil for a store without one.
func lifecycleLockOf(store any) func(int64) storage.LeaderLock {
	if locks, ok := store.(interface {
		LifecycleLock(int64) storage.LeaderLock
	}); ok {
		return locks.LifecycleLock
	}
	return nil
}

// innerLockOf is the store's pool for locks taken inside an operation (secrets, the storage
// budget, backup names, MySQL runs), nil for a store without one.
func innerLockOf(store any) func(int64) storage.LeaderLock {
	if locks, ok := store.(interface {
		InnerLock(int64) storage.LeaderLock
	}); ok {
		return locks.InnerLock
	}
	return nil
}
