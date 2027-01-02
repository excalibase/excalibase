package provisioner

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// One look: what is there is there, what fails fails, and what is not there yet is said at once, also when the wait has no time.
func TestLookOnceLooksOnceAndDoesNotWait(t *testing.T) {
	broken := errors.New("it will never come")
	for name, c := range map[string]struct {
		there bool
		err   error
		want  error
	}{"there": {there: true}, "not yet": {want: ErrNotYet}, "broken": {err: broken, want: broken}} {
		looks := 0
		p := Poller{Interval: time.Second, Now: time.Now, After: func(time.Duration) <-chan time.Time {
			t.Errorf("%s: it waited", name)
			return time.After(0)
		}}
		ready := func(context.Context) (bool, error) { looks++; return c.there, c.err }
		left := func(context.Context) ([]string, error) {
			looks++
			if c.there {
				return nil, c.err
			}
			return []string{"pod-1"}, c.err
		}
		for wait, err := range map[string]error{
			"until ready": p.WaitUntilReady(LookOnce(t.Context()), "it", ready),
			"until clear": p.WaitUntilClear(LookOnce(t.Context()), "it", left),
		} {
			if !errors.Is(err, c.want) || errors.Is(err, ErrWaitTimeout) {
				t.Errorf("%s, %s: %v, want %v", name, wait, err, c.want)
			}
		}
		if looks != 2 {
			t.Errorf("%s: %d looks in two waits", name, looks)
		}
	}
}

// A resume of Postgres that looks once holds nobody up, and the same call again goes on until the primary is ready.
func TestAPostgresResumeThatLooksOnceIsAskedAgain(t *testing.T) {
	mock := k8s.NewMockClient()
	mock.CRDs[pauseTestClusterKey] = newHibernationTestCluster(3)
	client := &readyAfterClient{MockClient: mock, readyAfter: 6}
	prov := NewPostgreSQLProvisioner(client, "")
	prov.resumeTimeout, prov.resumePoll = time.Hour, time.Hour
	soon, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tries := 1
	for ; ; tries++ {
		err := prov.Resume(LookOnce(soon), pauseTestNS, pauseTestProject)
		if err == nil {
			break
		}
		if soon.Err() != nil {
			t.Fatalf("look %d waited instead of answering at once: %v", tries, err)
		}
		if !errors.Is(err, ErrNotYet) || tries > 20 {
			t.Fatalf("try %d: %v", tries, err)
		}
	}
	if tries < 2 {
		t.Error("it was ready at the first look: this test shows nothing")
	}
}

// The namespace of a MySQL project stays while its servers are still stopping, also for a delete that looks once.
func TestAMySQLDeleteThatLooksOnceKeepsTheNamespaceForItsServers(t *testing.T) {
	s, prov := deletedWithServers(t, 1, 2)
	for look := range 2 {
		if err := prov.Deprovision(LookOnce(t.Context()), mysqlTestNS, mysqlTestProject); !errors.Is(err, ErrNotYet) || s.deletes != 0 {
			t.Fatalf("look %d: %v, the namespace was deleted %d times", look, err, s.deletes)
		}
	}
	if err := prov.Deprovision(LookOnce(t.Context()), mysqlTestNS, mysqlTestProject); err != nil || s.deletes != 1 || s.before != 0 {
		t.Errorf("the servers are gone: %v, the namespace was deleted %d times, with %d servers", err, s.deletes, s.before)
	}
}

// A firewall that is not up yet is not one that is down for good.
func TestAWaitForTheFirewallThatLooksOnceSaysNotYet(t *testing.T) {
	err := WaitHostFirewall(LookOnce(t.Context()), behindGuard(t, "starting", false), NewPoller(time.Hour, time.Hour))
	if !errors.Is(err, ErrNotYet) || errors.Is(err, ErrHostFirewallDown) {
		t.Errorf("answered %v", err)
	}
}

// A port its predecessor still holds, or a firewall not up yet, is no failure for a start that looks once.
func TestAStartOnAHeldPortThatLooksOnceSaysNotYet(t *testing.T) {
	for _, refused := range []error{errors.New("listen tcp :30001: bind: address already in use"), ErrHostFirewallDown} {
		err := StartHoldingPort(LookOnce(t.Context()), &refusingStarts{refusals: 1, err: refused}, NewPoller(time.Hour, time.Hour), "c")
		if !errors.Is(err, ErrNotYet) || errors.Is(err, ErrHostFirewallDown) {
			t.Errorf("%v: answered %v", refused, err)
		}
	}
}
