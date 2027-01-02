package handler

import (
	"bytes"
	"fmt"
	"log"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func TestARefusedDeleteKeepsItsInnerPartInTheLog(t *testing.T) {
	var kept bytes.Buffer
	before := log.Writer()
	log.SetOutput(&kept)
	t.Cleanup(func() { log.SetOutput(before) })
	writeDeprovisionError(httptest.NewRecorder(), fmt.Errorf("persist PAUSING state for proj-b: %w", &storage.DatabaseHoldsAppsError{ProjectID: "proj-b", HeldBy: "proj-a"}))
	if !strings.Contains(kept.String(), "persist PAUSING state") {
		t.Fatalf("log = %q", kept.String())
	}
}

func TestAProtectedDeleteKeepsItsIDInTheLog(t *testing.T) {
	var kept bytes.Buffer
	before := log.Writer()
	log.SetOutput(&kept)
	t.Cleanup(func() { log.SetOutput(before) })
	writeDeprovisionError(httptest.NewRecorder(), fmt.Errorf("%w for proj-b", service.ErrDeletionProtected))
	if !strings.Contains(kept.String(), "proj-b") {
		t.Fatalf("log = %q", kept.String())
	}
}
