package handler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func listedStanding(t *testing.T, phase string) any {
	t.Helper()
	r, store, mock := fullRouter(t)
	seedInstance(store, mock)
	if phase != "" {
		b := k8s.BuildManualBackup(domain.NewInfraNames("test-db"), "org1-test-db", "b1")
		_ = unstructured.SetNestedMap(b.Object, map[string]interface{}{"phase": phase, "error": "cannot proceed with the backup",
			"startedAt": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)}, "status")
		mock.CRDs["org1-test-db/b1"] = b
	}
	w := doRequest(r, "GET", "/api/provision/test-db/backup/list", "")
	if w.Code != 200 {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return body["backupStanding"]
}

func TestBackupListSaysWhenNoBackupHasFinished(t *testing.T) {
	if got := listedStanding(t, "failed"); got != "overdue" {
		t.Fatalf("every backup failed: backupStanding = %v", got)
	}
	if got := listedStanding(t, ""); got != "overdue" {
		t.Fatalf("no backup at all: backupStanding = %v", got)
	}
	if got := listedStanding(t, "started"); got != nil {
		t.Fatalf("a backup runs now: backupStanding = %v", got)
	}
}

// unlistableCluster refuses every list of custom resources.
type unlistableCluster struct{ *k8s.MockClient }

func (unlistableCluster) ListCRDs(context.Context, schema.GroupVersionResource, string) ([]*unstructured.Unstructured, error) {
	return nil, errors.New("dial tcp 10.0.0.1:443: refused")
}

func TestBackupListThatCannotReadTheBackupsIsAnErrorNotAnEmptyList(t *testing.T) {
	dir := t.TempDir()
	store, _ := storage.NewFileSystemStore(dir)
	mock := k8s.NewMockClient()
	seedInstance(store, mock)
	backups := NewBackupHandler(service.NewBackupService(store, unlistableCluster{mock}, dir, testBackupStorage()))
	r := chi.NewRouter()
	r.Route("/api/provision/{projectId}/backup", backups.Routes)
	w := doRequest(r, "GET", "/api/provision/test-db/backup/list", "")
	if w.Code != 500 || strings.Contains(w.Body.String(), "10.0.0.1") || strings.Contains(w.Body.String(), `"backups"`) {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
}
