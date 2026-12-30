package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

// EXC-1422: with the database away a good upload link is told to try again,
// and the same link works when it is back.
func TestAnUploadLinkAnswersTryAgainWhileTheBucketCannotBeRead(t *testing.T) {
	rig := newLinkRig(t)
	out := rig.mintUpload(t, 8)
	down := chi.NewRouter()
	NewStorageHandler(newStubbedStorageService(t, failingBucketLookup{rig.store}, rig.backend, nil), nil).PublicRoutes(down)
	working := rig.r

	rig.r = down
	w := rig.put(t, out, []byte("12345678"), nil)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get(headerRetryAfter) == "" {
		t.Fatalf("database away: %d %q %s", w.Code, w.Header().Get(headerRetryAfter), w.Body.String())
	}
	if strings.Contains(w.Body.String(), "catalogue down") {
		t.Errorf("the answer shows why the read failed: %s", w.Body.String())
	}

	rig.r = working
	if w := rig.put(t, out, []byte("12345678"), nil); w.Code != http.StatusOK {
		t.Fatalf("the same link with the database back: %d %s", w.Code, w.Body.String())
	}
}
