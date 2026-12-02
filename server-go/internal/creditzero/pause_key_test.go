package creditzero

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestPausesOfTwoContainersWithTheSameServiceIdHaveDifferentKeys(t *testing.T) {
	first := Paused{Kind: "valkey", ContainerID: "prj-one", ServiceID: "cache"}
	second := Paused{Kind: "valkey", ContainerID: "prj-two", ServiceID: "cache"}
	if first.Key() == second.Key() {
		t.Fatalf("both pauses share the key %q", first.Key())
	}
}

func TestAKeyOfANativeKindIsUnchangedByItsContainer(t *testing.T) {
	row := Paused{Kind: KindApp, ProjectID: "p", ContainerID: "prj-one", ServiceID: "a"}
	if got := row.Key(); got != "app/p/a" {
		t.Fatalf("key %q, want app/p/a", got)
	}
}

// A paused container that is deleted takes its pause rows with it. The org does not
// escape the credit that way: the next pass reads the running services again, so a new
// container's service is paused the same as the deleted one's was.
func TestANewContainerInACreditZeroOrgIsPausedAfterTheOldOneIsDeleted(t *testing.T) {
	r := newRig(zeroOrg(at(-grace)))
	fresh := service(KindApp, "a-new", 2000, 2048, time.Hour)
	fresh.ContainerID = "prj-new"
	r.store.holdings["org-1"] = holding(2000, 2048, fresh)
	if len(r.store.paused["org-1"]) != 0 {
		t.Fatal("the deleted container left a pause row behind")
	}
	if err := r.enforcer.Pass(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := r.store.pausedIDs("org-1"); !slices.Equal(got, []string{"a-new"}) {
		t.Fatalf("the new container's service must be paused again: %v (%v)", got, *r.events)
	}
}

// A service of a newer kind has no project id, only a container. Its stuck state is read by the
// same key the failure was recorded under, or its failing pause would hold the org's pass for good.
func TestAStuckServiceWithOnlyAContainerIsSkippedSoItCannotBlockTheOthers(t *testing.T) {
	r := newRig(zeroOrg(at(-grace)))
	cache := service("valkey", "cache", 1000, 1024, time.Hour)
	cache.ProjectID, cache.ContainerID = "", "prj-one"
	r.store.holdings["org-1"] = holding(1500, 1536, service(KindApp, "old", 500, 512, 2*time.Hour), cache)
	r.work.pauseErr = map[string]error{"cache": errors.New("pods remain")}
	// Each pass retries the pause because the clock moves past its backoff, so only the stuck
	// check can let the pass go on to the older service.
	for failures := 0; failures < 8; failures++ {
		_ = r.enforcer.Pass(context.Background())
		r.store.now = r.store.now.Add(creditPauseBackoffMax)
		r.store.zero["org-1"] = r.store.now.Add(-grace)
	}
	if got := r.store.pausedIDs("org-1"); !slices.Contains(got, "old") {
		t.Fatalf("once the cache sits at the backoff cap the pass moves on: %v (%v)", got, *r.events)
	}
}
