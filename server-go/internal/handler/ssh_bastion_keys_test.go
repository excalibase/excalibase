package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

type fakeKeyList struct {
	after string
	list  sshkeys.KeyList
	err   error
}

func (f *fakeKeyList) KeysAfter(_ context.Context, after string) (sshkeys.KeyList, error) {
	f.after = after
	return f.list, f.err
}

func getKeyList(t *testing.T, lister *fakeKeyList, url string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	NewSSHBastionKeysHandler(lister).list(w, httptest.NewRequest(http.MethodGet, url, nil))
	return w
}

func TestSSHBastionKeyList_ServesTheListWithItsCursor(t *testing.T) {
	expires := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	lister := &fakeKeyList{list: sshkeys.KeyList{Cursor: "812", Snapshot: false, Keys: []sshkeys.KeyChange{
		{ID: "sshk_a", Fingerprint: "SHA256:aaa", ExpiresAt: &expires},
		{ID: "sshk_b", Fingerprint: "SHA256:bbb", Revoked: true},
	}}}
	w := getKeyList(t, lister, SSHBastionKeysPath+"?after=800")
	if w.Code != http.StatusOK || lister.after != "800" {
		t.Fatalf("code=%d after=%q", w.Code, lister.after)
	}
	var got struct {
		Cursor   string `json:"cursor"`
		Snapshot bool   `json:"snapshot"`
		Keys     []struct {
			ID          string     `json:"id"`
			Fingerprint string     `json:"fingerprint"`
			ExpiresAt   *time.Time `json:"expiresAt"`
			Revoked     bool       `json:"revoked"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Cursor != "812" || got.Snapshot || len(got.Keys) != 2 || !got.Keys[1].Revoked || got.Keys[0].ExpiresAt == nil || !got.Keys[0].ExpiresAt.Equal(expires) {
		t.Fatalf("body = %s", w.Body.String())
	}
}

// Only what the bastion needs is sent: no user, no key name, no key blob.
func TestSSHBastionKeyList_SendsNoAccountData(t *testing.T) {
	lister := &fakeKeyList{list: sshkeys.KeyList{Cursor: "1", Snapshot: true, Keys: []sshkeys.KeyChange{{ID: "sshk_a", Fingerprint: "SHA256:aaa"}}}}
	body := getKeyList(t, lister, SSHBastionKeysPath).Body.String()
	for _, field := range []string{"user", "name", "public", "email", "algorithm"} {
		if strings.Contains(strings.ToLower(body), field) {
			t.Errorf("the list carries %q: %s", field, body)
		}
	}
	if !strings.Contains(body, `"keys":[`) || lister.after != "" {
		t.Fatalf("body=%s after=%q", body, lister.after)
	}
}

// An empty list is an empty array, never null, so the bastion's copy is
// replaced by nothing rather than kept.
func TestSSHBastionKeyList_AnEmptySnapshotIsAnEmptyArray(t *testing.T) {
	body := getKeyList(t, &fakeKeyList{list: sshkeys.KeyList{Cursor: "5", Snapshot: true}}, SSHBastionKeysPath).Body.String()
	if !strings.Contains(body, `"keys":[]`) {
		t.Fatalf("body = %s", body)
	}
}

func TestSSHBastionKeyList_AStoreFailureIs503WithNoDetail(t *testing.T) {
	w := getKeyList(t, &fakeKeyList{err: errors.New("pq: secret detail")}, SSHBastionKeysPath)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "secret detail") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

// A cursor longer than any xid8 is refused before the store sees it.
func TestSSHBastionKeyList_RefusesAnOverlongCursor(t *testing.T) {
	lister := &fakeKeyList{}
	w := getKeyList(t, lister, SSHBastionKeysPath+"?after="+strings.Repeat("9", 64))
	if w.Code != http.StatusBadRequest || lister.after != "" {
		t.Fatalf("code=%d after=%q", w.Code, lister.after)
	}
}
