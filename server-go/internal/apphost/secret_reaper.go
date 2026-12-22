package apphost

import (
	"strings"
)

// StaleSecretPaths lists the vault entries an edit leaves with no variable
// pointing at them: secrets the old env held that the new env no longer holds
// (removed, renamed, or turned into a literal or a reference). Only entries
// under the app's own prefix are named, so an edit can never reach a path
// that is not this app's to delete.
func StaleSecretPaths(projectID, appID string, old, now []EnvVar) []string {
	prefix := AppSecretPrefix(projectID, appID)
	kept := make(map[string]bool, len(now))
	for _, v := range now {
		if v.Kind == KindSecret && v.Secret != nil {
			kept[v.Secret.Path] = true
		}
	}
	var stale []string
	for _, v := range old {
		if v.Kind != KindSecret || v.Secret == nil {
			continue
		}
		path := v.Secret.Path
		if strings.HasPrefix(path, prefix) && !kept[path] && !containsPath(stale, path) {
			stale = append(stale, path)
		}
	}
	return stale
}

func containsPath(paths []string, path string) bool {
	for _, p := range paths {
		if p == path {
			return true
		}
	}
	return false
}

// SecretDeleter removes one vault entry for good (the platform vault keeps no
// older versions: a delete drops the row).
type SecretDeleter interface {
	Delete(path string) error
}

// reapingStore removes the vault entry of every secret variable an update
// drops, once the row write has gone through and no deploy the platform may
// still render points at it (EXC-1105).
type reapingStore struct {
	Store
	reaper *SecretReaper
}

// ReapingSecrets wraps the app store so a successful Update also deletes the
// vault entries of secret variables the new env no longer holds, unless a kept
// deploy still references them (see SecretReaper). With no vault the store is
// returned as it is.
func ReapingSecrets(inner Store, vault SecretDeleter, deploys DeployStore) Store {
	if vault == nil {
		return inner
	}
	return &reapingStore{Store: inner, reaper: NewSecretReaper(vault, deploys, inner)}
}

// Update writes first and deletes after: a failed or stale write never loses a
// secret a variable still points at. The old record is read just before the
// write; it drives deletes only while it is the version being replaced, which
// the version-checked write then guarantees. A delete that fails is logged and
// does not fail the request: the row is already right, and the leftover is the
// state before this change.
func (s *reapingStore) Update(app *App, expectedVersion int) error {
	old, readErr := s.Store.Get(app.ProjectID, app.ID)
	if err := s.Store.Update(app, expectedVersion); err != nil {
		return err
	}
	if readErr != nil || old == nil || old.Version != expectedVersion {
		return nil
	}
	s.reaper.Reap(app.ProjectID, app.ID, StaleSecretPaths(app.ProjectID, app.ID, old.Env, app.Env))
	return nil
}
