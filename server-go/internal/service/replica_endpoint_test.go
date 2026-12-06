package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A replica is reached from inside the cluster only until it inherits its source's allow-list, bans and
// IPv6 rules (PR 2): a public port of its own would be an exposure the source's fences do not cover.
func TestAReadReplicaCannotBeOpenedToThePublic(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.instance.Kind, h.instance.SourceProjectID = domain.KindReadReplica, "proj-src0001"
	h.svc.instances = &stubInstanceLookup{inst: h.instance}
	_, err := h.svc.SetPublic(context.Background(), endpointProject, true)
	if !errors.Is(err, ErrReplicaNotPublic) {
		t.Fatalf("err %v", err)
	}
	if h.serviceExists(t) {
		t.Error("a public Service was made for a replica")
	}
	if rows := h.store.rows; len(rows) != 0 {
		t.Errorf("a port was allocated: %v", rows)
	}
}

func TestAPrimaryCanStillBeOpenedToThePublic(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	if _, err := h.svc.SetPublic(context.Background(), endpointProject, true); errors.Is(err, ErrReplicaNotPublic) {
		t.Fatalf("a primary was refused as a replica: %v", err)
	}
}
