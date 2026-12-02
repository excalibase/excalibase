package creditzero

import "testing"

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
