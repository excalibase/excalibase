package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/locktest"
)

// addressStore is a platform store with accounts whose address is due.
type addressStore struct {
	storage.PlatformStore
	*accountsAsked
	locks *locktest.Source
}

func (s addressStore) LeaderLock(key int64) storage.LeaderLock { return s.locks.Lock(key) }
func (addressStore) SetEmailHasher(*emailhash.Hasher)          { /* the fake changes no address */ }

func TestThePassOverAddressesWaitsForTheGate(t *testing.T) {
	t.Setenv("ACCOUNT_EMAIL_HASH_KEY", strings.Repeat("k", emailhash.MinKeyLen))
	runsOnlyOnceAllowed(t, emailRetentionInterval, func(t *testing.T, refuse func(context.Context) error) func() bool {
		work := &accountsAsked{asked: []time.Time{time.Now().Add(-2 * accountdelete.HashAddressAfter)}}
		t.Cleanup(wireEmailRetention(config.AppConfig{}, addressStore{accountsAsked: work, locks: locktest.NewSource()}, nil, nil, refuse))
		return func() bool { left, _ := work.seen(); return left == 0 }
	})
	if !slices.Contains(wiredCalls(t), "wireEmailRetention(cfg, sqlStore, alerts, adminAlertNotifier(cfg, sqlStore, mail, alerts), refuseRemoving)") {
		t.Error("the question the server asks does not reach the pass over addresses")
	}
}
