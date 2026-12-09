package fakestore

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/keyprop"
)

func TestKeyCapHoldsUnderRandomSequences(t *testing.T) {
	const owner = "owner-1"
	for seed := int64(1); seed <= 200; seed++ {
		store := NewTokens()
		keyprop.Run(t, keyprop.World{
			Store: store, Owner: owner,
			Held: func() []*domain.AccessToken {
				held := make([]*domain.AccessToken, 0, len(store.ByHash))
				for _, key := range store.ByHash {
					held = append(held, key)
				}
				return held
			},
			Age: func(passed time.Duration) {
				for _, key := range store.ByHash {
					if key.ExpiresAt != nil {
						earlier := key.ExpiresAt.Add(-passed)
						key.ExpiresAt = &earlier
					}
				}
			},
		}, seed, 80)
	}
}
