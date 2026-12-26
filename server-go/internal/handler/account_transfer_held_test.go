package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/credgen"
)

// A transfer held back says why and from when it works; one made with an old sign-in asks for a new one.
func TestWriteTransferError_HeldAndStale(t *testing.T) {
	held := httptest.NewRecorder()
	writeTransferError(held, &accountdelete.OwnershipHeldError{Until: time.Date(2027, 1, 2, 3, 45, 0, 0, time.UTC)})
	if held.Code != http.StatusConflict || !strings.Contains(held.Body.String(), "you can transfer ownership from 2 January 2027, 03:45 UTC") {
		t.Fatalf("held: %d %s", held.Code, held.Body)
	}
	stale := httptest.NewRecorder()
	writeTransferError(stale, credgen.ErrStale)
	if stale.Code != http.StatusUnauthorized {
		t.Fatalf("stale: %d %s", stale.Code, stale.Body)
	}
}
