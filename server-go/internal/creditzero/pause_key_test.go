package creditzero

import (
	"context"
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
