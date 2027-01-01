package handler

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestDBEndpointShowsTheDatabasesIPv6AddressOnlyWhenItHasOne(t *testing.T) {
	view := service.DBEndpointView{ProjectID: "proj-abc", Host: "proj-abc.db.excalibase.io", Port: 30111, IPv6Address: "2001:db8:0:2a:db00::10"}
	w := dbEndpointCall(t, &fakeDBEndpoints{view: view}, http.MethodGet, "")
	if !strings.Contains(w.Body.String(), `"ipv6Address":"2001:db8:0:2a:db00::10"`) {
		t.Fatalf("body %s", w.Body.String())
	}
	view.IPv6Address = ""
	w = dbEndpointCall(t, &fakeDBEndpoints{view: view}, http.MethodGet, "")
	if strings.Contains(w.Body.String(), "ipv6") {
		t.Fatalf("with the flag off the body is as before, got %s", w.Body.String())
	}
}

func TestDBEndpointIPv6ErrorsMapToTheirMeaning(t *testing.T) {
	cases := map[error]int{
		service.ErrDBIPv6Unavailable:                                    http.StatusServiceUnavailable,
		fmt.Errorf("allocate: %w", domain.ErrDBIPv6Exhausted):           http.StatusServiceUnavailable,
		fmt.Errorf("%w: answers on \"\"", service.ErrDBIPv6NotObserved): http.StatusServiceUnavailable,
	}
	for err, code := range cases {
		w := dbEndpointCall(t, &fakeDBEndpoints{err: err}, http.MethodGet, "")
		if w.Code != code {
			t.Errorf("%v: status = %d, want %d", err, w.Code, code)
		}
	}
}

// A change refused because another operation holds the project is a conflict
// to retry, not a server fault.
func TestDBEndpointABusyProjectIsAConflict(t *testing.T) {
	err := fmt.Errorf("%w (proj-1)", service.ErrProjectOperationRunning)
	w := dbEndpointCall(t, &fakeDBEndpoints{err: err}, http.MethodPut, `{"publicEnabled": true}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", w.Code)
	}
}
