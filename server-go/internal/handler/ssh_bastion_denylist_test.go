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

	"github.com/excalibase/provisioning-poc/internal/sshtunnel"
)

type fakeDenyList struct {
	after string
	list  sshtunnel.DenyList
	err   error
}

func (f *fakeDenyList) DenyAfter(_ context.Context, after string) (sshtunnel.DenyList, error) {
	f.after = after
	return f.list, f.err
}

func getDenyList(t *testing.T, lister *fakeDenyList, url string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	NewSSHBastionDenyListHandler(lister).list(w, httptest.NewRequest(http.MethodGet, url, nil))
	return w
}

func TestSSHBastionDenyList_ServesTheEntriesWithTheirCursor(t *testing.T) {
	until := time.Date(2026, 12, 12, 11, 0, 0, 0, time.UTC)
	lister := &fakeDenyList{list: sshtunnel.DenyList{Cursor: "77", Entries: []sshtunnel.DenyEntry{
		{CIDR: "203.0.113.7/32", ExpiresAt: until}, {CIDR: "2001:db8:1:2::/64", ExpiresAt: until},
	}}}
	w := getDenyList(t, lister, SSHBastionDenyListPath+"?after=70")
	if w.Code != http.StatusOK || lister.after != "70" {
		t.Fatalf("code=%d after=%q", w.Code, lister.after)
	}
	var got struct {
		Cursor   string `json:"cursor"`
		Snapshot bool   `json:"snapshot"`
		Entries  []struct {
			CIDR      string    `json:"cidr"`
			ExpiresAt time.Time `json:"expiresAt"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Cursor != "77" || got.Snapshot || len(got.Entries) != 2 || got.Entries[1].CIDR != "2001:db8:1:2::/64" || !got.Entries[0].ExpiresAt.Equal(until) {
		t.Fatalf("body = %s", w.Body.String())
	}
}

// Only the address and its expiry: never why, who or how often.
func TestSSHBastionDenyList_SendsOnlyAddressesAndExpiries(t *testing.T) {
	lister := &fakeDenyList{list: sshtunnel.DenyList{Cursor: "1", Snapshot: true, Entries: []sshtunnel.DenyEntry{{CIDR: "203.0.113.7/32"}}}}
	body := getDenyList(t, lister, SSHBastionDenyListPath).Body.String()
	for _, field := range []string{"note", "reason", "hits", "created", "user"} {
		if strings.Contains(strings.ToLower(body), field) {
			t.Errorf("the list carries %q: %s", field, body)
		}
	}
}

func TestSSHBastionDenyList_AnEmptySnapshotIsAnEmptyArray(t *testing.T) {
	body := getDenyList(t, &fakeDenyList{list: sshtunnel.DenyList{Cursor: "5", Snapshot: true}}, SSHBastionDenyListPath).Body.String()
	if !strings.Contains(body, `"entries":[]`) {
		t.Fatalf("body = %s", body)
	}
}

func TestSSHBastionDenyList_AStoreFailureIs503WithNoDetail(t *testing.T) {
	w := getDenyList(t, &fakeDenyList{err: errors.New("pq: secret detail")}, SSHBastionDenyListPath)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "secret detail") {
		t.Fatalf("code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestSSHBastionDenyList_RefusesAnOverlongCursor(t *testing.T) {
	lister := &fakeDenyList{}
	w := getDenyList(t, lister, SSHBastionDenyListPath+"?after="+strings.Repeat("9", 64))
	if w.Code != http.StatusBadRequest || lister.after != "" {
		t.Fatalf("code=%d after=%q", w.Code, lister.after)
	}
}
