package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
)

// matrixDenyList answers every pull with an empty snapshot.
type matrixDenyList struct{}

func (matrixDenyList) DenyAfter(context.Context, string) (sshtunnel.DenyList, error) {
	return sshtunnel.DenyList{Cursor: "1", Snapshot: true}, nil
}

const bastionDenyReader = "svcSSHBastionDenyList"

func getBastionDenyList(router http.Handler, token string) int {
	req := httptest.NewRequest(http.MethodGet, handler.SSHBastionDenyListPath, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

// EXC-966: the deny-list is the bastion's pull, with its own capability; the
// other bastion grants do not read it and no human reaches it.
func TestSSHBastionDenyList_ReachesOnlyTheDenyListGrant(t *testing.T) {
	router, who := bastionRouter(t, true)
	internal := custommw.MarkInternalListener(router)
	if code := getBastionDenyList(internal, who[bastionDenyReader]); code != http.StatusOK {
		t.Fatalf("the deny-list grant = %d", code)
	}
	for caller, want := range map[string]int{
		callerAnonymous:    http.StatusUnauthorized,
		callerDeveloper:    http.StatusForbidden,
		callerAdminSession: http.StatusForbidden,
		callerAdminWrite:   http.StatusForbidden,
		bastionCallsOnly:   http.StatusForbidden,
		bastionKeyReader:   http.StatusForbidden,
		"svcS3":            http.StatusForbidden,
	} {
		if code := getBastionDenyList(internal, who[caller]); code != want {
			t.Errorf("%s = %d, want %d", caller, code, want)
		}
	}
}

func TestSSHBastionDenyList_IsUnmountedOnTheEdgeAndWithTheFlagOff(t *testing.T) {
	router, who := bastionRouter(t, true)
	if code := getBastionDenyList(router, who[bastionDenyReader]); code != http.StatusNotFound {
		t.Errorf("on the edge = %d, want 404", code)
	}
	off, offWho := bastionRouter(t, false)
	if code := getBastionDenyList(custommw.MarkInternalListener(off), offWho[bastionDenyReader]); code != http.StatusNotFound {
		t.Errorf("with the flag off = %d, want 404", code)
	}
}
