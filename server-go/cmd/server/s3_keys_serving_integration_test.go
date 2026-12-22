//go:build integration

package main

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

type memSecrets struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *memSecrets) Put(project, id, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m[project+"/"+id] = secret
	return nil
}

func (s *memSecrets) Get(project, id string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if secret, ok := s.m[project+"/"+id]; ok {
		return secret, nil
	}
	return "", s3keys.ErrSecretMissing
}

func (s *memSecrets) Delete(project, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, project+"/"+id)
	return nil
}

type allowAll struct{}

func (allowAll) CanUse(context.Context, string, string) (bool, error) { return true, nil }

type anyBucket struct{}

func (anyBucket) BucketExists(context.Context, string, string) (bool, error) { return true, nil }

// EXC-1106 against the real platform database and the real wiring: a key of a
// project in its deletion grace is refused, and works again when the deletion
// is cancelled; the key row is never touched.
func TestS3Keys_AProjectInItsDeletionGraceRefusesItsKeyAndTakesItBackOnCancel(t *testing.T) {
	platform := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	if err := platform.CreateUser(ctx, &domain.User{ID: "s3-dev", Username: "s3-dev", Email: "s3-dev@example.test", PasswordHash: "x", Role: "user", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := platform.Create(&domain.DatabaseInstance{ProjectID: "proj-s3", OrgID: "org-s3", OwnerID: "s3-dev",
		DBType: domain.PostgreSQL, Tier: domain.Free, Status: string(domain.StatusActive), Namespace: "excalibase-proj-s3"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	keys := s3keys.NewService(s3keys.NewPostgresStore(platform.DB()), &memSecrets{m: map[string]string{}}, allowAll{}, anyBucket{})
	serveS3KeysByProject(config.AppConfig{ProvisioningReplicas: 1}, keys, platform)
	_, key, err := keys.Create(ctx, s3keys.CreateRequest{ProjectID: "proj-s3", Name: "nas", Actor: "s3-dev",
		Permissions: s3keys.Permissions{Read: true, Write: true, Delete: true}})
	if err != nil {
		t.Fatal(err)
	}
	setStatus := func(status domain.ProvisioningStage) {
		t.Helper()
		if _, err := platform.DB().ExecContext(ctx, `UPDATE database_instances SET status = $1 WHERE project_id = 'proj-s3'`, string(status)); err != nil {
			t.Fatal(err)
		}
		orgguard.Invalidate()
	}
	access := func(op s3keys.Operation) error {
		_, _, err := keys.Access(ctx, key.AccessKeyID, "photos", op)
		return err
	}
	everyOp(t, "control, an active project", access, nil)
	for _, status := range []domain.ProvisioningStage{domain.StatusPendingDeletion, domain.StatusDeleting, domain.StatusBackupsPendingDelete} {
		setStatus(status)
		everyOp(t, string(status), access, s3keys.ErrProjectNotServing)
	}
	// A project that exists but is not running keeps its files readable and takes no change; a deleted project
	// passes through PAUSING on its way to PENDING_DELETION (EXC-1106).
	for _, status := range []domain.ProvisioningStage{domain.StatusPausing, domain.StatusPaused, domain.StageFailed} {
		setStatus(status)
		if err := access(s3keys.OpRead); err != nil {
			t.Fatalf("%s: the files stay readable: %v", status, err)
		}
		for _, op := range []s3keys.Operation{s3keys.OpWrite, s3keys.OpDelete} {
			if err := access(op); !errors.Is(err, s3keys.ErrProjectNotServing) {
				t.Fatalf("%s: op %d must be refused, got %v", status, op, err)
			}
		}
	}
	for _, status := range []domain.ProvisioningStage{domain.StatusUpgrading, domain.StatusResuming} {
		setStatus(status)
		everyOp(t, string(status), access, nil)
	}
	setStatus(domain.StatusPendingDeletion)
	setStatus(domain.StatusActive) // the deletion was cancelled
	if err := access(s3keys.OpWrite); err != nil {
		t.Fatalf("the key must come back with the project: %v", err)
	}
}

// everyOp runs read, write and delete and wants each to end in want (nil: allowed).
func everyOp(t *testing.T, label string, access func(s3keys.Operation) error, want error) {
	t.Helper()
	for _, op := range []s3keys.Operation{s3keys.OpRead, s3keys.OpWrite, s3keys.OpDelete} {
		if err := access(op); !errors.Is(err, want) || (want == nil && err != nil) {
			t.Fatalf("%s, op %d: %v, want %v", label, op, err, want)
		}
	}
}
