package main

import "github.com/excalibase/provisioning-poc/internal/storage"

// containerFinderOf is the project container reader a store offers, or nil when
// the store (the file store, a test double) holds no containers. A guard or
// resolver with none refuses a prj- id instead of passing it as unknown.
func containerFinderOf(store any) storage.ContainerFinder {
	finder, ok := store.(storage.ContainerFinder)
	if !ok {
		return nil
	}
	return finder
}

// containerReplicasOf is what says whether a project container holds a read replica, or nil when the store
// holds no containers; the workload guard then refuses a prj- id it cannot answer for.
func containerReplicasOf(store any) storage.ContainerReplicaChecker {
	checker, ok := store.(storage.ContainerReplicaChecker)
	if !ok {
		return nil
	}
	return checker
}
