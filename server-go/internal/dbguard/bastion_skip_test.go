package dbguard

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/attackview"
)

// EXC-966: a login through the SSH bastion reaches the database from the
// bastion pod's address, never the client's, so the failed-login rule sees
// every tunnel user as that one address. Pod addresses come from the cluster's
// private pod range, which no ban may name, so the detector can never ban the
// bastion and cut every tunnel; the attack view carries no pod label to match
// on, and none is needed.
func TestTick_NeverBansTheSSHBastionPodWhateverItsFailures(t *testing.T) {
	bastionPods := []string{"10.42.3.17", "10.0.1.200", "172.20.0.5", "fd00:10:42::17"}
	var sources []attackview.Source
	for _, address := range bastionPods {
		sources = append(sources, logins(address, 1_000_000), syns(address, 1_000_000))
	}
	r := newRig(t, reportOf(database(projectA, sources...)))
	result := r.tick(t)
	if len(r.banner.added) != 0 || result.Placed != 0 || result.WouldPlace != 0 {
		t.Fatalf("a bastion pod address was banned: %+v", r.banner.added)
	}
}
