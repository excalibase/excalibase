package sshtunnel

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type bans struct {
	byProject map[string][]domain.DBEndpointBan
	asked     time.Time
	err       error
}

func (b *bans) ListDBBans(_ context.Context, projectID string, now time.Time) ([]domain.DBEndpointBan, error) {
	b.asked = now
	return b.byProject[projectID], b.err
}

func TestBanList_AnAddressInABanOfThatProjectIsBanned(t *testing.T) {
	future := time.Now().Add(time.Hour)
	lister := &bans{byProject: map[string][]domain.DBEndpointBan{
		projectP: {{ProjectID: projectP, CIDR: "203.0.113.0/24", ExpiresAt: future}, {ProjectID: projectP, CIDR: "2001:db8::/64", ExpiresAt: future}},
	}}
	list := NewBanList(lister)
	cases := []struct {
		project, address string
		want             bool
	}{
		{projectP, clientAddr, true},
		{projectP, "2001:db8::1", true},
		{projectP, "198.51.100.1", false},
		{projectQ, clientAddr, false},
		{projectP, "::ffff:203.0.113.7", true},
	}
	for _, c := range cases {
		got, err := list.Banned(context.Background(), c.project, c.address)
		if err != nil || got != c.want {
			t.Errorf("%s %s = %v %v, want %v", c.project, c.address, got, err, c.want)
		}
	}
	if lister.asked.IsZero() {
		t.Fatal("bans were read with no time, so lapsed ones would count")
	}
}

func TestBanList_ALapsedBanOrAMalformedOneBansNothing(t *testing.T) {
	lister := &bans{byProject: map[string][]domain.DBEndpointBan{
		projectP: {{CIDR: "203.0.113.0/24", ExpiresAt: time.Now().Add(-time.Minute)}, {CIDR: "nonsense", ExpiresAt: time.Now().Add(time.Hour)}},
	}}
	if got, err := NewBanList(lister).Banned(context.Background(), projectP, clientAddr); err != nil || got {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestBanList_ReadFailureOrBadAddressIsAnError(t *testing.T) {
	if _, err := NewBanList(&bans{err: errStoreDown}).Banned(context.Background(), projectP, clientAddr); err == nil {
		t.Fatal("a failed read banned nobody")
	}
	if _, err := NewBanList(&bans{}).Banned(context.Background(), projectP, "nope"); err == nil {
		t.Fatal("an unparseable address passed")
	}
}
