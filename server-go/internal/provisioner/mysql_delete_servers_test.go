package provisioner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// stoppingServers is a cluster whose MySQL servers are listed a few times more after their cluster is gone.
type stoppingServers struct {
	*k8s.MockClient
	mu      sync.Mutex
	servers int
	looks   int // how many looks still find them; negative: they never go
	listErr error
	onList  func()
	hangs   bool
	// before is how many servers stood, and when, as the namespace was deleted.
	before  int
	sentAt  time.Time
	clock   *stepClock
	deletes int
}

func (s *stoppingServers) namespaceGoes() bool {
	return slices.Contains(s.Calls, "DeleteNamespace:"+mysqlTestNS)
}

func (s *stoppingServers) GetPods(ctx context.Context, namespace, selector string) ([]corev1.Pod, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.onList != nil {
		s.onList()
	}
	waiting := !s.namespaceGoes()
	if waiting && s.hangs {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if waiting && s.listErr != nil {
		return nil, s.listErr
	}
	if s.looks == 0 {
		return nil, nil
	}
	if s.looks > 0 {
		s.looks--
	}
	pods := make([]corev1.Pod, s.servers)
	for i := range pods {
		pods[i] = corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("moco-proj-my1-mysql-%d", i), Namespace: namespace}}
	}
	return pods, nil
}

func (s *stoppingServers) DeleteNamespace(ctx context.Context, name string) error {
	s.mu.Lock()
	s.before, s.deletes = 0, s.deletes+1
	if s.looks != 0 {
		s.before = s.servers
	}
	s.sentAt = s.clock.now
	s.mu.Unlock()
	return s.MockClient.DeleteNamespace(ctx, name)
}

// stepClock moves only when somebody waits.
type stepClock struct{ now time.Time }

func (c *stepClock) poller(limit time.Duration) Poller {
	return Poller{Interval: 2 * time.Second, Timeout: limit, Now: func() time.Time { return c.now },
		After: func(d time.Duration) <-chan time.Time {
			c.now = c.now.Add(d)
			done := make(chan time.Time, 1)
			done <- c.now
			return done
		}}
}

var deleteStart = time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)

// deletedWithServers waits by the step clock, so a busy machine changes nothing.
func deletedWithServers(t *testing.T, servers, looks int) (*stoppingServers, *MySQLProvisioner) {
	t.Helper()
	mock := k8s.NewMockClient()
	mock.Namespaces[mysqlTestNS] = true
	s := &stoppingServers{MockClient: mock, servers: servers, looks: looks, clock: &stepClock{now: deleteStart}}
	prov := NewMySQLProvisioner(s)
	prov.SetPollers(s.clock.poller(5*time.Minute), s.clock.poller(5*time.Minute))
	return s, prov
}

func deleteMySQL(ctx context.Context, prov *MySQLProvisioner) error {
	return prov.Deprovision(ctx, mysqlTestNS, mysqlTestProject)
}

// A namespace deleted around a stopping server stands for minutes, so it goes after the servers.
func TestMySQLNamespaceGoesAfterItsServers(t *testing.T) {
	s, prov := deletedWithServers(t, 1, 3)
	if err := deleteMySQL(context.Background(), prov); err != nil {
		t.Fatal(err)
	}
	if s.deletes != 1 || s.before != 0 {
		t.Errorf("the namespace was deleted %d times, with %d servers still stopping", s.deletes, s.before)
	}
}

func TestMySQLDeleteWithThreeServers(t *testing.T) {
	s, prov := deletedWithServers(t, 3, 2)
	if err := deleteMySQL(context.Background(), prov); err != nil {
		t.Fatal(err)
	}
	if s.before != 0 {
		t.Errorf("%d servers were still stopping", s.before)
	}
}

// Servers that never go: the namespace is deleted after the wait's own limit, and the delete then fails as before,
// once the limit for the namespace is over too.
func TestMySQLServersThatStayDoNotHoldTheDeleteUp(t *testing.T) {
	s, prov := deletedWithServers(t, 1, -1)
	err := deleteMySQL(context.Background(), prov)
	if !errors.Is(err, ErrWaitTimeout) {
		t.Fatalf("err = %v, want the namespace's timeout", err)
	}
	waited, whole := s.sentAt.Sub(deleteStart), s.clock.now.Sub(deleteStart)
	if s.deletes != 1 || waited < time.Minute || waited > 90*time.Second || whole > waited+5*time.Minute+4*time.Second {
		t.Errorf("deletes %d, namespace after %s, failed after %s", s.deletes, waited, whole)
	}
}

func TestMySQLDeleteGoesOnWhenServersCannotBeListed(t *testing.T) {
	for name, set := range map[string]func(*stoppingServers, *MySQLProvisioner){
		"refused": func(s *stoppingServers, _ *MySQLProvisioner) { s.listErr = errors.New("forbidden") },
		// Only real time ends a question nobody answers.
		"silent": func(s *stoppingServers, p *MySQLProvisioner) {
			s.hangs = true
			p.SetPollers(s.clock.poller(50*time.Millisecond), s.clock.poller(50*time.Millisecond))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, prov := deletedWithServers(t, 1, 0)
			set(s, prov)
			if err := deleteMySQL(context.Background(), prov); err != nil {
				t.Fatal(err)
			}
			if s.Namespaces[mysqlTestNS] {
				t.Error("the namespace is still there")
			}
		})
	}
}

// A caller that ends during the wait leaves the namespace; the next run finishes the delete.
func TestMySQLDeleteCutWhileServersStopIsFinished(t *testing.T) {
	s, prov := deletedWithServers(t, 1, -1)
	ctx, cancel := context.WithCancel(context.Background())
	s.onList = cancel
	if err := deleteMySQL(ctx, prov); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want canceled", err)
	}
	if s.deletes != 0 || !s.Namespaces[mysqlTestNS] {
		t.Fatal("the namespace was deleted for a caller that had ended")
	}
	s.looks = 1
	if err := deleteMySQL(context.Background(), prov); err != nil {
		t.Fatal(err)
	}
	if s.Namespaces[mysqlTestNS] || s.before != 0 {
		t.Errorf("namespace there: %t, servers still stopping: %d", s.Namespaces[mysqlTestNS], s.before)
	}
}

func TestMySQLDeleteOfAStoppedDatabaseDoesNotWait(t *testing.T) {
	s, prov := deletedWithServers(t, 1, 0)
	if err := deleteMySQL(context.Background(), prov); err != nil {
		t.Fatal(err)
	}
	if !s.sentAt.Equal(deleteStart) {
		t.Errorf("waited %s for servers that were gone", s.sentAt.Sub(deleteStart))
	}
}

// A second delete finds the namespace going and only waits for it.
func TestMySQLDeleteAgainWithTheNamespaceGoing(t *testing.T) {
	s, prov := deletedWithServers(t, 1, 2)
	s.Namespaces[mysqlTestNS] = false
	s.TerminatingNamespaces = map[string]bool{mysqlTestNS: true}
	if err := deleteMySQL(context.Background(), prov); err != nil {
		t.Fatal(err)
	}
	if s.deletes != 0 {
		t.Error("the namespace was deleted again")
	}
}
