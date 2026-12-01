package hostlogs

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/enginestats"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

type switchLeader struct{ leads bool }

func (l *switchLeader) IsLeader(context.Context) (bool, error) { return l.leads, nil }

func leaderShipper(leader Leader) (*Shipper, *endlessEngine) {
	engine := &endlessEngine{&fakeEngine{containers: []enginestats.Container{
		{ID: "db-a", Name: provisioner.DatabaseContainerName("proj-a"), State: "running"}}}}
	return New(Deps{Engine: engine, Cursors: &fakeCursors{}, Pusher: &fakePusher{}, Flags: features.NewStatic(), Leader: leader,
		Instances: instances{dockerProject("proj-a", domain.Free, "db-a")}, DailyBytes: 1 << 30,
		Now: func() time.Time { return now }, RetryDelay: time.Millisecond}), engine
}

// EXC-914: two replicas on one host would each follow every container and push
// every line to Loki twice. Only the leading replica follows; a replica that
// loses the lead lets go of what it was following.
func TestOnlyTheLeadingReplicaFollowsContainers(t *testing.T) {
	leader := &switchLeader{leads: false}
	shipper, _ := leaderShipper(leader)
	defer shipper.Stop()
	if err := shipper.Scan(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if shipper.following() != 0 {
		t.Fatalf("a replica that does not lead follows %d containers", shipper.following())
	}
	leader.leads = true
	if err := shipper.Scan(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if shipper.following() != 1 {
		t.Fatalf("the leader follows %d containers, want 1", shipper.following())
	}
	leader.leads = false
	if err := shipper.Scan(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if shipper.following() != 0 {
		t.Errorf("a replica that lost the lead still follows %d containers", shipper.following())
	}
}

type failingLeader struct{}

func (failingLeader) IsLeader(context.Context) (bool, error) { return false, context.DeadlineExceeded }

func TestAReplicaThatCannotProveItLeadsFollowsNothing(t *testing.T) {
	shipper, _ := leaderShipper(failingLeader{})
	defer shipper.Stop()
	if err := shipper.Scan(context.Background(), false); err == nil {
		t.Error("an unreadable leadership was not reported")
	}
	if shipper.following() != 0 {
		t.Errorf("follows %d containers without the lead", shipper.following())
	}
}

// leadsAlways is the leader of a test that is not about leadership.
type leadsAlways struct{}

func (leadsAlways) IsLeader(context.Context) (bool, error) { return true, nil }

// A shipper nobody gave a leader to ships nothing: fail closed, like a sweep
// whose store has no leader lock.
func TestAShipperWithNoLeaderFollowsNothing(t *testing.T) {
	shipper, _ := leaderShipper(nil)
	defer shipper.Stop()
	if err := shipper.Scan(context.Background(), false); err == nil {
		t.Error("a shipper with no leader ran")
	}
	if shipper.following() != 0 {
		t.Errorf("follows %d containers with no leader", shipper.following())
	}
}
