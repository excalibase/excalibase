package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/handler"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

// matrixKeyList answers every pull with an empty snapshot.
type matrixKeyList struct{}

func (matrixKeyList) KeysAfter(context.Context, string) (sshkeys.KeyList, error) {
	return sshkeys.KeyList{Cursor: "1", Snapshot: true}, nil
}

const (
	bastionKeyReader = "svcSSHBastionKeys"
	bastionCallsOnly = "svcSSHBastionCallsOnly"
)

func getBastion(router http.Handler, token string) int {
	req := httptest.NewRequest(http.MethodGet, handler.SSHBastionKeysPath, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w.Code
}

// EXC-966: the key list is the bastion's pull, with its own capability; the
// tunnel-call grants do not read it and no human reaches it.
func TestSSHBastionKeyList_ReachesOnlyTheKeyListGrant(t *testing.T) {
	router, who := bastionRouter(t, true)
	internal := custommw.MarkInternalListener(router)
	code := getBastion(internal, who[bastionKeyReader])
	if code != http.StatusOK {
		t.Fatalf("the key-list grant = %d", code)
	}
	for caller, want := range map[string]int{
		callerAnonymous:    http.StatusUnauthorized,
		callerDeveloper:    http.StatusForbidden,
		callerAdminSession: http.StatusForbidden,
		callerAdminWrite:   http.StatusForbidden,
		bastionCallsOnly:   http.StatusForbidden,
		bastionRecheckOnly: http.StatusForbidden,
		"svcS3":            http.StatusForbidden,
	} {
		code := getBastion(internal, who[caller])
		if code != want {
			t.Errorf("%s = %d, want %d", caller, code, want)
		}
	}
}

func TestSSHBastionKeyList_IsUnmountedOnTheEdgeAndWithTheFlagOff(t *testing.T) {
	router, who := bastionRouter(t, true)
	code := getBastion(router, who[bastionKeyReader])
	if code != http.StatusNotFound {
		t.Errorf("on the edge = %d, want 404", code)
	}
	off, offWho := bastionRouter(t, false)
	code = getBastion(custommw.MarkInternalListener(off), offWho[bastionKeyReader])
	if code != http.StatusNotFound {
		t.Errorf("with the flag off = %d, want 404", code)
	}
}
