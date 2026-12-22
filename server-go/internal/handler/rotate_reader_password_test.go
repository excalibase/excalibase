package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// EXC-1090: a project with a filed read-only login is shown its new password too, once, never cached,
// never in the audit row, and never again from the credentials route.
func TestRotateShowsTheReaderPasswordOnceUncachedAndUnaudited(t *testing.T) {
	audit := &recordingAudit{}
	r, vault := rotateRouterSeeded(t, audit, func(_ *inMemoryInstanceStore, v *fakeVault) {
		v.data["projects/rot-proj/credentials/excalibase_reader"] = map[string]string{"username": "excalibase_reader", "password": "the-old-reader-password"}
	})
	w := rotatePost(r, "")
	if w.Code != http.StatusOK {
		t.Fatalf("rotate %d: %s", w.Code, w.Body.String())
	}
	var rotated map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &rotated)
	filed := vault.data["projects/rot-proj/credentials/excalibase_reader"]["password"]
	if filed == "" || filed == "the-old-reader-password" || rotated["readerPassword"] != filed || rotated["readerUsername"] != "excalibase_reader" {
		t.Errorf("rotate answered reader %v/%v, the vault holds %q", rotated["readerUsername"], rotated["readerPassword"], filed)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	read := httptest.NewRecorder()
	r.ServeHTTP(read, httptest.NewRequest(http.MethodGet, "/api/provision/"+oneTimeRotProject+"/credentials", nil))
	if strings.Contains(read.Body.String(), filed) || strings.Contains(read.Body.String(), "readerPassword") {
		t.Errorf("the credentials route returned the reader password: %s", read.Body.String())
	}
	if len(audit.entries) != 1 || strings.Contains(audit.entries[0].Details, filed) {
		t.Errorf("audit %+v, want one reset entry without the reader password", audit.entries)
	}
}
