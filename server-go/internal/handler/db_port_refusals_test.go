package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// portErrorWriters are the four answers for a change to a database port.
var portErrorWriters = map[string]func(http.ResponseWriter, error){
	"public port":       writeDBEndpointError,
	"allow-list":        func(w http.ResponseWriter, err error) { writeDBAllowListError(w, "proj-abc", err) },
	"blocked addresses": func(w http.ResponseWriter, err error) { writeDBBansError(w, "proj-abc", err) },
	"read address":      func(w http.ResponseWriter, err error) { writeDBReadAddressError(w, "proj-abc", err) },
}

func portRefusalText(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return body.Error
}

// portRefusalCase is one refusal of the service and the answer it must get.
type portRefusalCase struct {
	name       string
	err        error
	status     int
	sentence   string
	retryAfter bool
}

var portRefusalCases = []portRefusalCase{
	{"suspended owner", fmt.Errorf("open: %w", orgguard.ErrOrgSuspended), http.StatusForbidden, orgguard.Message, false},
	{"standing unreadable", fmt.Errorf("%w: read users: dial tcp 10.0.0.9:5432: refused", orgguard.ErrCheckUnavailable),
		http.StatusServiceUnavailable, orgguard.ErrCheckUnavailable.Error(), true},
	{"restore running", fmt.Errorf("project proj-abc: %w", service.ErrPortWaitsForRestore),
		http.StatusServiceUnavailable, service.ErrPortWaitsForRestore.Error(), true},
}

// assertPortRefusal writes tc's error through write and checks the code, the sentence, that no internal detail
// is shown, and whether the caller is told when to retry.
func assertPortRefusal(t *testing.T, write func(http.ResponseWriter, error), tc portRefusalCase) {
	t.Helper()
	w := httptest.NewRecorder()
	write(w, tc.err)
	if w.Code != tc.status {
		t.Fatalf("status %d, want %d (%s)", w.Code, tc.status, w.Body.String())
	}
	if got := portRefusalText(t, w); got != tc.sentence {
		t.Fatalf("sentence %q, want %q", got, tc.sentence)
	}
	if strings.Contains(w.Body.String(), "10.0.0.9") || strings.Contains(w.Body.String(), "proj-abc") {
		t.Fatalf("internal detail in %s", w.Body.String())
	}
	if got := w.Header().Get(headerRetryAfter) != ""; got != tc.retryAfter {
		t.Fatalf("Retry-After present %v, want %v", got, tc.retryAfter)
	}
}

// A refusal of the service itself says what to do, with the code that fits it, on every port route.
func TestAPortRefusedByTheServiceAnswersItsOwnCodeAndSentence(t *testing.T) {
	for route, write := range portErrorWriters {
		for _, tc := range portRefusalCases {
			t.Run(route+"/"+tc.name, func(t *testing.T) { assertPortRefusal(t, write, tc) })
		}
	}
}

// A project on its way out cannot have its port opened: a conflict, not a server fault.
func TestOpeningThePortOfADeletedProjectIsAConflict(t *testing.T) {
	err := fmt.Errorf("project is being deleted; %w", service.ErrProjectNotActive)
	w := dbEndpointCall(t, &fakeDBEndpoints{err: err}, http.MethodPut, `{"publicEnabled":true}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

// Through the route: a suspended owner's port change is 403, not 500.
func TestPutDBEndpointOfASuspendedOwnerIsForbidden(t *testing.T) {
	w := dbEndpointCall(t, &fakeDBEndpoints{err: orgguard.ErrOrgSuspended}, http.MethodPut, `{"publicEnabled":true}`)
	if w.Code != http.StatusForbidden || portRefusalText(t, w) != orgguard.Message {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}
