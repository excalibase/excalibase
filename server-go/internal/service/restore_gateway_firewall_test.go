package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// refusingFirewallDocker is the engine proxy as a restore saw it on a single host: the database's own start went
// through, then the firewall read unhealthy for a while, and the gateway's start was refused at once.
type refusingFirewallDocker struct {
	*recordingDocker
	mu sync.Mutex
	// refusals is how many gateway starts the firewall refuses before it is healthy again; -1 is never.
	refusals int
	// unhealthyReads is how many health reads still say not healthy once a start was refused.
	unhealthyReads int
	down           bool
	gatewayStarts  int
}

func (d *refusingFirewallDocker) HostFirewallHealthy(context.Context) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down && d.unhealthyReads > 0 {
		d.unhealthyReads--
		return false, nil
	}
	if d.down && d.refusals < 0 {
		return false, nil
	}
	d.down = false
	return true, nil
}

func (d *refusingFirewallDocker) StartContainer(ctx context.Context, id string) error {
	if strings.HasSuffix(id, "-documentdb") {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.down || d.refusals != 0 {
			if d.refusals > 0 {
				d.refusals--
			}
			d.down = true
			return fmt.Errorf("start container %s: %w", id, provisioner.ErrHostFirewallDown)
		}
		d.gatewayStarts++
	}
	return d.recordingDocker.StartContainer(ctx, id)
}

func replaceWithFirewall(t *testing.T, firewall *refusingFirewallDocker, f documentDBInPlaceFixture) error {
	t.Helper()
	quickFirewallPollers(t)
	if firewall.refusals >= 0 {
		// This firewall gets healthy again: the wait ends right then, and a busy machine must not run out of time before.
		restoreFirewallPoller = provisioner.NewPoller(time.Millisecond, 30*time.Second)
	}
	ctx := context.Background()
	target, err := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, domain.RestoreRequest{})
	if err != nil {
		t.Fatalf("target: %v", err)
	}
	f.adapter.SetDockerClient(firewall)
	return f.adapter.ReplaceDatabase(ctx, f.inst, target)
}

// The firewall reads unhealthy for a moment after the database starts: the gateway waits for it, it does not fail the restore.
func TestRestoreWaitsForTheFirewallBeforeTheRebuiltGatewayStarts(t *testing.T) {
	f := newDocumentDBInPlaceFixture(t)
	firewall := &refusingFirewallDocker{recordingDocker: f.docker, refusals: 1, unhealthyReads: 2}
	if err := replaceWithFirewall(t, firewall, f); err != nil {
		t.Fatalf("replace: %v (calls %v)", err, f.docker.calls)
	}
	if firewall.gatewayStarts != 1 {
		t.Fatalf("the gateway started %d times: %v", firewall.gatewayStarts, f.docker.calls)
	}
}

// A firewall that stays down never lets a tenant start: the restore fails with the firewall's error, bounded.
func TestRestoreNeverStartsTheGatewayWhileTheFirewallStaysDown(t *testing.T) {
	f := newDocumentDBInPlaceFixture(t)
	firewall := &refusingFirewallDocker{recordingDocker: f.docker, refusals: -1}
	err := replaceWithFirewall(t, firewall, f)
	if !errors.Is(err, provisioner.ErrHostFirewallDown) {
		t.Fatalf("replace = %v", err)
	}
	if firewall.gatewayStarts != 0 {
		t.Fatalf("the gateway started with the firewall down: %v", f.docker.calls)
	}
}
