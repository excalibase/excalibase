package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakeHeldActions is the restorer: it records what it was asked and answers as set.
type fakeHeldActions struct {
	restoreErr, linkErr error
	refused             bool
	checkErr            error
	restored            []service.HeldRestoreRequest
	linked              []service.HeldDownloadRequest

	// The served download: what authorizing answers, and what was asked and recorded.
	authorize func(service.HeldServeRequest) (*service.HeldDownloadTarget, error)
	mu        sync.Mutex
	served    []service.HeldServeRequest
	starts    []string
}

func (f *fakeHeldActions) AuthorizeDownload(_ context.Context, req service.HeldServeRequest) (*service.HeldDownloadTarget, error) {
	f.mu.Lock()
	f.served = append(f.served, req)
	f.mu.Unlock()
	return f.authorize(req)
}

func (f *fakeHeldActions) RecordDownloadStart(_ context.Context, target *service.HeldDownloadTarget, _, rangeHeader string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, target.BackupID+" "+rangeHeader)
}

func (f *fakeHeldActions) recorded() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.starts...)
}

func (f *fakeHeldActions) CanRestore(context.Context, string, storage.RetainedServiceBackup) (bool, error) {
	return !f.refused, f.checkErr
}

func (f *fakeHeldActions) Restore(_ context.Context, req service.HeldRestoreRequest) (*service.HeldRestoreStarted, error) {
	f.restored = append(f.restored, req)
	if f.restoreErr != nil {
		return nil, f.restoreErr
	}
	return &service.HeldRestoreStarted{DatabaseID: "newdb", DatabaseName: req.DatabaseName, ProjectID: "prj-1", Status: "PROVISIONING"}, nil
}

func (f *fakeHeldActions) DownloadLink(_ context.Context, req service.HeldDownloadRequest) (*service.HeldDownloadLink, error) {
	f.linked = append(f.linked, req)
	if f.linkErr != nil {
		return nil, f.linkErr
	}
	return &service.HeldDownloadLink{URL: "https://store.example/x?sig=1", ExpiresAt: time.Unix(5000, 0).UTC(), Filename: "shop-bk-a.dump"}, nil
}

func restoreRouter(role string, actions *fakeHeldActions) (http.Handler, *fakeHeldBackups) {
	source := &fakeHeldBackups{byOrg: map[string][]storage.RetainedServiceBackup{"o1": {heldRecord("bk-a", "o1")}}}
	h := NewRetainedBackupsHandler(source, roleMember{"o1", "u1", role})
	h.SetActions(actions)
	return heldRouter(h), source
}

func postHeld(h http.Handler, path, userID, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	if userID != "" {
		req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: userID}))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

const (
	restorePath = "/orgs/o1/retained-backups/bk-a/restore"
	linkPath    = "/orgs/o1/retained-backups/bk-a/download-link"
)

func TestAnAdminRestoresAHeldBackupAndIsToldTheNewDatabase(t *testing.T) {
	actions := &fakeHeldActions{}
	h, _ := restoreRouter("admin", actions)
	w := postHeld(h, restorePath, "u1", `{"databaseName":"restored"}`)
	if w.Code != http.StatusAccepted {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["databaseId"] != "newdb" || got["status"] != "PROVISIONING" {
		t.Fatalf("%v %s", err, w.Body)
	}
	want := service.HeldRestoreRequest{OrgID: "o1", BackupID: "bk-a", ActorID: "u1", DatabaseName: "restored", ClientIP: actions.restored[0].ClientIP}
	if len(actions.restored) != 1 || actions.restored[0] != want {
		t.Fatalf("asked %+v", actions.restored)
	}
	if empty := postHeld(h, restorePath, "u1", ``); empty.Code != http.StatusAccepted {
		t.Fatalf("a restore with no body names no database: %d %s", empty.Code, empty.Body)
	}
}

func TestOnlyAnOwnerOrAdminRestoresOrDownloadsAHeldBackup(t *testing.T) {
	for role, want := range map[string]int{"owner": http.StatusAccepted, "admin": http.StatusAccepted, "developer": http.StatusForbidden, "viewer": http.StatusForbidden, "": http.StatusForbidden} {
		actions := &fakeHeldActions{}
		h, _ := restoreRouter(role, actions)
		if w := postHeld(h, restorePath, "u1", `{}`); w.Code != want {
			t.Errorf("restore as %q: %d, want %d", role, w.Code, want)
		}
		wantLink := map[int]int{http.StatusAccepted: http.StatusOK, http.StatusForbidden: http.StatusForbidden}[want]
		if w := postHeld(h, linkPath, "u1", ``); w.Code != wantLink {
			t.Errorf("download as %q: %d, want %d", role, w.Code, wantLink)
		}
		if want == http.StatusForbidden && (len(actions.restored) != 0 || len(actions.linked) != 0) {
			t.Errorf("role %q: a refused caller reached the restorer", role)
		}
	}
}

func TestSomeoneOutsideTheOrgOrSignedOutRestoresNothing(t *testing.T) {
	actions := &fakeHeldActions{}
	h, _ := restoreRouter("admin", actions)
	for _, path := range []string{"/orgs/o2/retained-backups/bk-a/restore", "/orgs/o2/retained-backups/bk-a/download-link"} {
		if w := postHeld(h, path, "u1", `{}`); w.Code != http.StatusNotFound {
			t.Errorf("%s outside the org: %d", path, w.Code)
		}
		if w := postHeld(h, path, "", `{}`); w.Code != http.StatusUnauthorized {
			t.Errorf("%s signed out: %d", path, w.Code)
		}
	}
	if len(actions.restored)+len(actions.linked) != 0 {
		t.Fatal("the restorer was reached")
	}
}

func TestARestoreFailureIsToldPlainlyAndWithoutInternals(t *testing.T) {
	cases := map[string]struct {
		err    error
		status int
		says   string
	}{
		"not restorable yet": {service.ErrHeldRestoreNotRestorable, http.StatusConflict, "not restorable yet"},
		"unfinished backup":  {service.ErrHeldBackupNotCompleted, http.StatusConflict, "did not finish"},
		"expiring":           {service.ErrHeldBackupExpiring, http.StatusConflict, "expires too soon"},
		"project gone":       {service.ErrHeldRestoreProjectGone, http.StatusConflict, "no longer exists"},
		"a newer Postgres":   {service.ErrHeldBackupNewer, http.StatusConflict, "download it instead"},
		"store not readable": {fmt.Errorf("get 10.0.0.1: %w", service.ErrHeldBackupUnreadable), http.StatusServiceUnavailable, "nothing was changed; try again"},
		"not found":          {storage.ErrRetainedBackupNotFound, http.StatusNotFound, "not found"},
		"suspended org":      {orgguard.ErrOrgSuspended, http.StatusForbidden, ""},
		"name taken":         {service.ErrDatabaseNameTaken, http.StatusConflict, ""},
		"credit used up":     {&planbudget.Refusal{Dimension: "CPU", CreditExhausted: true}, http.StatusConflict, "your credit is used up"},
		"plan is full":       {&planbudget.Refusal{Dimension: "MEMORY"}, http.StatusConflict, "plan budget exceeded"},
		"not on this server": {service.ErrHeldRestoreNotConfigured, http.StatusNotImplemented, "not available"},
		"unexpected":         {errors.New("pq: connection refused at 10.0.0.1"), http.StatusInternalServerError, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h, _ := restoreRouter("admin", &fakeHeldActions{restoreErr: c.err})
			w := postHeld(h, restorePath, "u1", `{}`)
			if w.Code != c.status || !strings.Contains(w.Body.String(), c.says) || strings.Contains(w.Body.String(), "10.0.0.1") {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}

func TestARestoreBodyThatIsNotAPlainNameIsRefused(t *testing.T) {
	actions := &fakeHeldActions{}
	h, _ := restoreRouter("admin", actions)
	for _, body := range []string{`{"databaseName":1}`, `not json`, `{"location":"s3://x/y"}`, `{"databaseName":"` + strings.Repeat("a", 200) + `"}`} {
		if w := postHeld(h, restorePath, "u1", body); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d", body, w.Code)
		}
	}
	if len(actions.restored) != 0 {
		t.Fatal("a refused body reached the restorer")
	}
}

func TestADownloadLinkIsShownOnceAndNeverCached(t *testing.T) {
	h, _ := restoreRouter("admin", &fakeHeldActions{})
	w := postHeld(h, linkPath, "u1", ``)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "https://store.example/x?sig=1") || !strings.Contains(w.Body.String(), "expiresAt") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("a signed link must not be cached: %q", w.Header().Get("Cache-Control"))
	}
	for name, err := range map[string]error{"files": service.ErrHeldNotDownloadable, "unfinished": service.ErrHeldBackupNotCompleted} {
		g, _ := restoreRouter("admin", &fakeHeldActions{linkErr: err})
		if r := postHeld(g, linkPath, "u1", ``); r.Code != http.StatusConflict {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
	}
}

func TestTheListSaysWhatEachHeldBackupCanDo(t *testing.T) {
	source := &fakeHeldBackups{byOrg: map[string][]storage.RetainedServiceBackup{"o1": {
		{ID: "pg", Kind: "database", Type: "pg_dump", Status: "COMPLETED", Location: "s3://b/database/prj-1/db/pg.dump", ContainerID: "prj-1"},
		{ID: "dd", Kind: "database", Type: "pg_basebackup", Status: "COMPLETED", Location: "s3://b/database/prj-1/db/dd.tar.gz", ContainerID: "prj-1"},
		{ID: "files", Kind: "storage", Type: "bucket_files", Status: "COMPLETED", Location: "files://projects/db/", ContainerID: "prj-1"},
	}}}
	h := heldRouter(NewRetainedBackupsHandler(source, roleMember{"o1", "u1", "admin"}))
	var got struct {
		Backups []map[string]any `json:"backups"`
	}
	if err := json.Unmarshal(getHeld(h, "/orgs/o1/retained-backups", "u1").Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]bool{"pg": {true, true}, "dd": {false, true}, "files": {false, false}}
	for _, b := range got.Backups {
		id := b["id"].(string)
		if b["restorable"] != want[id][0] || b["downloadable"] != want[id][1] {
			t.Errorf("%s: restorable %v downloadable %v", id, b["restorable"], b["downloadable"])
		}
	}
}

func TestWithoutARestorerThereAreNoWriteRoutes(t *testing.T) {
	_, h := twoOrgs()
	for _, path := range []string{restorePath, linkPath} {
		if w := postHeld(h, path, "u1", `{}`); w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

// The list and the single read offer Restore only where the restore would be taken (EXC-944).
func TestAHeldBackupOffersRestoreOnlyWhereItWouldBeTaken(t *testing.T) {
	for name, tc := range map[string]struct {
		actions *fakeHeldActions
		code    int
		offered string
	}{
		"taken":        {&fakeHeldActions{}, http.StatusOK, `"restorable":true`},
		"refused":      {&fakeHeldActions{refused: true}, http.StatusOK, `"restorable":false`},
		"not readable": {&fakeHeldActions{checkErr: errors.New("down")}, http.StatusInternalServerError, "could not read"},
	} {
		h, source := restoreRouter("admin", tc.actions)
		dump := heldRecord("bk-a", "o1")
		dump.Kind, dump.Type = service.HeldBackupKindDatabase, service.HeldBackupTypePgDump
		source.byOrg["o1"] = []storage.RetainedServiceBackup{dump}
		for _, path := range []string{"/orgs/o1/retained-backups", "/orgs/o1/retained-backups/bk-a"} {
			if w := getHeld(h, path, "u1"); w.Code != tc.code || !strings.Contains(w.Body.String(), tc.offered) {
				t.Errorf("%s %s: %d %s", name, path, w.Code, w.Body)
			}
		}
	}
}
