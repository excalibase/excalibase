package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// EXC-1422: the server's own wiring does not take a failed read for a missing project.
func TestTheServersProjectReadsTellDownFromGone(t *testing.T) {
	down := errors.New("connection refused")
	reads := map[string]func(storage.InstanceStore) error{
		"the namespace of a project's containers": func(s storage.InstanceStore) error {
			_, err := projectScopes{instances: s}.NamespaceOf("p1")
			return err
		},
		"a restore job's step": func(s storage.InstanceStore) error {
			return runRestoreStep(context.Background(), s, nil, &domain.RestoreJob{SourceProjectID: "p1"})
		},
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			store := fakestore.NewInstances()
			store.Err = down
			if err := read(store); !errors.Is(err, down) || strings.Contains(err.Error(), "not found") {
				t.Fatalf("down: %v", err)
			}
			if err := read(fakestore.NewInstances()); err == nil || !strings.Contains(err.Error(), "not found") {
				t.Fatalf("gone: %v", err)
			}
		})
	}
}
