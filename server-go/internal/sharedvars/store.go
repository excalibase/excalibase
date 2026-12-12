// Package sharedvars holds a project's shared variables: values several of its apps take by
// reference (${{ shared.NAME }}). A value is as sensitive as a secret app variable, so each one is
// its own vault entry, encrypted at rest exactly as an app's secrets are; the platform database
// holds no copy and the vault's path listing is the list of names.
package sharedvars

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/pkg/vault"
)

// MaxVariables caps what one project may keep.
const MaxVariables = 100

const valueKey = "value"

var (
	// ErrNotFound is a name the project has no variable for.
	ErrNotFound = errors.New("no such shared variable")
	// ErrInvalidName is a name an environment variable cannot have.
	ErrInvalidName = errors.New("invalid shared variable name")
	// ErrLimitReached is a new variable beyond MaxVariables.
	ErrLimitReached = fmt.Errorf("a project keeps at most %d shared variables", MaxVariables)
)

// Vault is the part of the vault client the store uses.
type Vault interface {
	Get(path string) (map[string]string, error)
	Put(path string, data map[string]string) error
	Delete(path string) error
	List(prefix string) ([]string, error)
}

// Serving says whether the project still exists and is not being torn down. A false answer is a
// project that is gone; an error is "could not tell", which refuses the write.
type Serving func(projectID string) (bool, error)

// Store reads and writes a project's shared variables.
type Store struct {
	vault   Vault
	serving Serving
}

func New(vault Vault, serving Serving) *Store { return &Store{vault: vault, serving: serving} }

// NewReader is a store that only reads: it has no way to check a project, so every write is refused.
func NewReader(vault Vault) *Store {
	return New(vault, func(string) (bool, error) { return false, errors.New("read-only shared variable store") })
}

// Prefix is where every shared variable of a project lives. It sits under the project's own vault
// prefix, so deleting the project removes them.
func Prefix(projectID string) string { return "projects/" + projectID + "/shared/" }

func path(projectID, name string) (string, error) {
	if err := apphost.ValidateEnvName(name); err != nil {
		return "", fmt.Errorf("%w: %q", ErrInvalidName, name)
	}
	return Prefix(projectID) + name, nil
}

// Names is the project's variable names, sorted.
func (s *Store) Names(projectID string) ([]string, error) {
	prefix := Prefix(projectID)
	paths, err := s.vault.List(prefix)
	if err != nil {
		return nil, fmt.Errorf("list shared variables: %w", err)
	}
	names := make([]string, 0, len(paths))
	for _, entry := range paths {
		names = append(names, strings.TrimPrefix(entry, prefix))
	}
	sort.Strings(names)
	return names, nil
}

// Get is one variable's value.
func (s *Store) Get(projectID, name string) (string, error) {
	entry, err := path(projectID, name)
	if err != nil {
		return "", err
	}
	record, err := s.vault.Get(entry)
	if errors.Is(err, vault.ErrNotFound) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read shared variable: %w", err)
	}
	if record[valueKey] == "" {
		return "", ErrNotFound
	}
	return record[valueKey], nil
}

// lock takes the project's secrets lock, the one project deletion holds while it wipes the project's vault
// prefix: a change either finishes before the wipe or starts after it and finds the project gone. The same
// lock makes the count behind the limit and the write that follows it one step.
func lock(projectID string) (func(), error) {
	unlock, err := edgefn.LockProjectSecrets(context.Background(), projectID)
	if err != nil {
		return nil, fmt.Errorf("shared variables of the project are busy: %w", err)
	}
	return unlock, nil
}

// requireServing is asked with the lock held, so it sees a deletion that wiped the project's prefix while
// this change waited: a write then would leave a secret in the vault for a project that is gone.
func (s *Store) requireServing(projectID string) error {
	serving, err := s.serving(projectID)
	if err != nil {
		return fmt.Errorf("check project: %w", err)
	}
	if !serving {
		return ErrNotFound
	}
	return nil
}

// Put creates or replaces a variable and says which. A read that fails is a failure, not "new": a
// write that cannot tell the two apart is refused.
func (s *Store) Put(projectID, name, value string) (created bool, err error) {
	entry, err := path(projectID, name)
	if err != nil {
		return false, err
	}
	unlock, err := lock(projectID)
	if err != nil {
		return false, err
	}
	defer unlock()
	if err := s.requireServing(projectID); err != nil {
		return false, err
	}
	_, err = s.Get(projectID, name)
	switch {
	case errors.Is(err, ErrNotFound):
		created = true
	case err != nil:
		return false, err
	}
	if created {
		names, err := s.Names(projectID)
		if err != nil {
			return false, err
		}
		if len(names) >= MaxVariables {
			return false, ErrLimitReached
		}
	}
	if err := s.vault.Put(entry, map[string]string{valueKey: value}); err != nil {
		return false, fmt.Errorf("store shared variable: %w", err)
	}
	return created, nil
}

// Delete removes a variable, or says there was none.
func (s *Store) Delete(projectID, name string) error {
	entry, err := path(projectID, name)
	if err != nil {
		return err
	}
	unlock, err := lock(projectID)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := s.Get(projectID, name); err != nil {
		return err
	}
	if err := s.vault.Delete(entry); err != nil {
		return fmt.Errorf("remove shared variable: %w", err)
	}
	return nil
}
