package sites

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// Twelve sites hang for as long as they may, one is well and the last on the list. The time of a pass ends before
// it, so a fixed order never gets there; a pass is made every five minutes.
func TestHangingSitesDoNotKeepTheLastOneWaitingForEver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		held := []*Site{}
		for i := range 12 {
			held = append(held, &Site{ID: fmt.Sprint("hangs", i)})
		}
		held = append(held, &Site{ID: "well"})
		passes, done := 0, false
		for ; !done && passes < 60; passes++ {
			ctx, cancel := context.WithTimeout(context.Background(), 7*time.Minute)
			_ = eachSite(ctx, held, func(ctx context.Context, site *Site) error {
				if site.ID == "well" {
					done = done || ctx.Err() == nil
					return ctx.Err()
				}
				<-ctx.Done()
				return ctx.Err()
			})
			cancel()
		}
		t.Logf("reached in pass %d", passes)
		if !done {
			t.Errorf("not reached in %d passes", passes)
		}
	})
}

// One site that hangs has a time of its own, so every other site is reached in the same pass.
func TestOneHangingSiteHoldsUpNoOtherInTheSamePass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for range 20 {
			ctx, cancel := context.WithTimeout(context.Background(), publishTimeout)
			reached := 0
			_ = eachSite(ctx, []*Site{{ID: "hangs"}, {ID: "a"}, {ID: "b"}}, func(ctx context.Context, site *Site) error {
				if site.ID == "hangs" {
					<-ctx.Done()
				}
				if ctx.Err() == nil {
					reached++
				}
				return ctx.Err()
			})
			cancel()
			if reached != 2 {
				t.Fatalf("%d of 2 good sites reached", reached)
			}
		}
	})
}
