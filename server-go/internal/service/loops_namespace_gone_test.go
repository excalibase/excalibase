package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// loopCase sets the project's status and what the API server says about its namespace, with every call into the
// namespace answering Forbidden, as it does once provisioning's rights went with the namespace.
type loopCase struct {
	status     string
	arrange    func(*k8s.MockClient)
	wantQuiet  bool
	wantCalled bool
}

func loopCases() map[string]loopCase {
	deleting, active, failed := string(domain.StatusDeleting), string(domain.StatusActive), string(domain.StageFailed)
	present := func(m *k8s.MockClient) { m.Namespaces = map[string]bool{testDeployNamespace: true} }
	return map[string]loopCase{
		"being deleted, namespace confirmed gone: left alone, quiet": {status: deleting, arrange: func(*k8s.MockClient) {}, wantQuiet: true},
		"being deleted, namespace still there: errors stay":          {status: deleting, arrange: present, wantCalled: true},
		"being deleted, lookup forbidden: errors stay": {status: deleting, wantCalled: true,
			arrange: func(m *k8s.MockClient) { m.NamespaceExistsError = errNamespaceForbidden }},
		"being deleted, lookup times out: errors stay": {status: deleting, wantCalled: true,
			arrange: func(m *k8s.MockClient) { m.NamespaceExistsError = context.DeadlineExceeded }},
		// A build that failed or was interrupted removes what it made, the namespace included, and keeps its row so
		// the failure can be read: nothing in that namespace will ever answer.
		"failed build, namespace confirmed gone: left alone, quiet":       {status: failed, arrange: func(*k8s.MockClient) {}, wantQuiet: true},
		"failed build, namespace still there: errors stay":                {status: failed, arrange: present, wantCalled: true},
		"live project that lost its namespace: a real fault, errors stay": {status: active, arrange: func(*k8s.MockClient) {}, wantCalled: true},
	}
}

func armLoop(t *testing.T, tc loopCase, ops ...string) (*AppDeployService, *k8s.MockClient) {
	t.Helper()
	svc, _, kube, app := blueGreenService(t, true, nil)
	svc.instances.(*fakestore.Instances).Items[app.ProjectID].Status = tc.status
	svc.SetNamespaceProber(kube)
	tc.arrange(kube)
	for _, op := range ops {
		kube.SetSlotError(op, errNamespaceForbidden)
	}
	kube.Calls = nil
	return svc, kube
}

func TestRetireExpiredStandbys_LeavesAProjectWhoseNamespaceIsConfirmedGoneAlone(t *testing.T) {
	for name, tc := range loopCases() {
		t.Run(name, func(t *testing.T) {
			svc, kube := armLoop(t, tc, "stamp", "retire")
			logged := captureLog(t)
			svc.RetireExpiredStandbys(context.Background(), time.Now())
			if got := called(kube, "Slot:"); got != tc.wantCalled {
				t.Fatalf("asked the namespace = %v, want %v (%v)", got, tc.wantCalled, kube.Calls)
			}
			if got := strings.Contains(logged(), "forbidden"); got == tc.wantQuiet {
				t.Fatalf("logged the forbidden answer = %v, want %v: %q", got, !tc.wantQuiet, logged())
			}
		})
	}
}

func TestSweepCanaries_LeavesAProjectWhoseNamespaceIsConfirmedGoneAlone(t *testing.T) {
	for name, tc := range loopCases() {
		t.Run(name, func(t *testing.T) {
			svc, kube := armLoop(t, tc, "canaries")
			logged := captureLog(t)
			svc.SweepCanaries(context.Background(), time.Now())
			if got := called(kube, "Slot:canaries"); got != tc.wantCalled {
				t.Fatalf("asked the namespace = %v, want %v (%v)", got, tc.wantCalled, kube.Calls)
			}
			if got := strings.Contains(logged(), "forbidden"); got == tc.wantQuiet {
				t.Fatalf("logged the forbidden answer = %v, want %v: %q", got, !tc.wantQuiet, logged())
			}
		})
	}
}
