package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type fakeQueue struct {
	did   []string
	found bool
	err   error
	seen  storage.QueueBefore
}

func (f *fakeQueue) RouteQueue(context.Context) (storage.Queue, error) {
	return storage.Queue{Open: 1, Before: f.seen}, f.err
}
func (f *fakeQueue) HoldRoute(_ context.Context, p string) (bool, bool, error) {
	f.did = append(f.did, "hold "+p)
	return f.found, true, f.err
}
func (f *fakeQueue) StartRoute(_ context.Context, p string) (bool, error) {
	f.did = append(f.did, "start "+p)
	return f.found, f.err
}
func (f *fakeQueue) Accept(_ context.Context, seen storage.QueueBefore) (bool, error) {
	f.did = append(f.did, "accept")
	return seen == f.seen, f.err
}

type queueAudit struct {
	entries []*domain.AuditEntry
	err     error
}

func (a *queueAudit) LogAudit(_ context.Context, e *domain.AuditEntry) error {
	a.entries = append(a.entries, e)
	return a.err
}

type queueDesk struct {
	queue *fakeQueue
	audit *queueAudit
	rung  []string
	h     http.Handler
}

func newQueueDesk() *queueDesk {
	d := &queueDesk{queue: &fakeQueue{found: true, seen: storage.QueueBefore{Jobs: 2, Highest: 9}}, audit: &queueAudit{}}
	r := chi.NewRouter()
	NewAdminQueueHandler(d.queue, d.audit, func(p string) { d.rung = append(d.rung, p) }).Routes(r)
	d.h = r
	return d
}

func (d *queueDesk) ask(method, path, body, role string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r = r.WithContext(auth.SetToken(auth.SetUser(r.Context(), &domain.User{ID: "staff-1", Role: role, Active: true}), &domain.AccessToken{Scopes: auth.ScopeSession}))
	w := httptest.NewRecorder()
	d.h.ServeHTTP(w, r)
	return w
}

const why = `{"reason":"taken back on the phone"}`

// Each click of staff stands in the audit log with a name before it is done; when it cannot be written, nothing is done.
func TestStaffHoldAndStartAJobWithTheirName(t *testing.T) {
	d := newQueueDesk()
	for _, what := range []string{"hold", "start"} {
		if w := d.ask("POST", "/p1/"+what, why, "platform_admin"); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", what, w.Code, w.Body)
		}
	}
	if got := strings.Join(d.queue.did, ","); got != "hold p1,start p1" || len(d.rung) != 2 {
		t.Errorf("did %s, rang %v", got, d.rung)
	}
	for i, e := range d.audit.entries {
		if e.UserID != "staff-1" || e.ProjectID != "p1" || !strings.Contains(e.Details, "on the phone") {
			t.Errorf("entry %d: %+v", i, e)
		}
	}
	d.audit.err = errors.New("disk full")
	if w := d.ask("POST", "/p1/hold", why, "platform_admin"); w.Code != http.StatusServiceUnavailable || len(d.queue.did) != 2 {
		t.Errorf("without a line in the audit log: %d, did %v", w.Code, d.queue.did)
	}
	d.audit.err, d.queue.found = nil, false
	if w := d.ask("POST", "/p1/start", why, "platform_admin"); w.Code != http.StatusNotFound {
		t.Errorf("no such job: %d", w.Code)
	}
}

// Staff say yes only to what they have seen.
func TestStaffSeeTheListBeforeTheyLetItGoOn(t *testing.T) {
	for body, want := range map[string]int{
		`{"reason":"looked","seen":{"jobs":2,"highest":9,"onHold":0}}`: http.StatusOK,
		`{"reason":"looked","seen":{"jobs":2,"highest":8,"onHold":0}}`: http.StatusConflict,
		`{"reason":"looked"}`:             http.StatusBadRequest,
		`{"seen":{"jobs":2,"highest":9}}`: http.StatusBadRequest,
		``:                                http.StatusBadRequest, `[]`: http.StatusBadRequest,
		`{"reason":"` + strings.Repeat("x", 5000) + `"}`: http.StatusBadRequest,
	} {
		d := newQueueDesk()
		if w := d.ask("POST", "/accept", body, "platform_admin"); w.Code != want {
			t.Errorf("%.60s: %d %s, want %d", body, w.Code, w.Body, want)
		}
		if asked := len(d.queue.did) == 1; asked != (want == http.StatusOK || want == http.StatusConflict) {
			t.Errorf("%.60s: did %v", body, d.queue.did)
		}
	}
	d := newQueueDesk()
	if w := d.ask("POST", "/..%2Fx/hold", why, "platform_admin"); w.Code != http.StatusBadRequest && w.Code != http.StatusNotFound || len(d.queue.did) != 0 {
		t.Errorf("a bad id: %d %v", w.Code, d.queue.did)
	}
	d.queue.err = errors.New("pq: secret detail")
	if w := d.ask("GET", "/", "", "platform_admin"); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "secret") {
		t.Errorf("our database is away: %d %s", w.Code, w.Body)
	}
}

func TestTheQueuesPageIsForStaffOnly(t *testing.T) {
	d := newQueueDesk()
	for _, role := range []string{"platform_operator", "user", ""} {
		for _, path := range []string{"/p1/hold", "/p1/start", "/accept"} {
			if w := d.ask("POST", path, why, role); w.Code != http.StatusNotFound {
				t.Errorf("%q %s: %d", role, path, w.Code)
			}
		}
	}
	if len(d.queue.did)+len(d.audit.entries) != 0 {
		t.Errorf("did %v", d.queue.did)
	}
}
