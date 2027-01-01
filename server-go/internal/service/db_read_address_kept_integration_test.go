//go:build integration

package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A read port keeps its number.
func TestAReadPortClosedByASuspensionKeepsItsNumber(t *testing.T) {
	for _, when := range []string{"before the write", "after the write", "after the look at the owner"} {
		t.Run(when, func(t *testing.T) { readPortKeptAcross(t, when) })
	}
}

// readPortKeptAcross lets the suspension land at one moment of the click.
func readPortKeptAcross(t *testing.T, when string) {
	t.Helper()
	ctx := context.Background()
	h := newReadHarness(t, 3, true)
	h.openPublic(t)
	old := h.enable(t).Port
	h.instance.OrgID = "org1"
	suspended := map[string]bool{}
	fs, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := fs.Create(h.instance.Clone()); err != nil {
		t.Fatal(err)
	}
	guard := orgguard.New(fs, func(context.Context) (map[string]bool, error) { return suspended, nil })
	h.svc.SetOrgGuard(guard)
	step := NewSuspendedEndpoints(fs, h.reader, guard, h.svc.claimer)
	kube := &suspendingKube{MockClient: h.kube, after: when == "after the write", primary: publicServiceName(h.instance), last: when == "after the look at the owner"}
	fired := false
	kube.suspend = func() { // once, wherever the fake cluster calls it
		if !fired {
			fired, suspended["org1"] = true, true
			if err := step.Stop(ctx, endpointProject); err != nil {
				t.Error(err)
			}
		}
	}
	h.svc.kube = kube
	_, err = h.reader.SetReadAddress(ctx, endpointProject, true)
	t.Logf("the click: %v (suspension ran: %t)", err, fired)
	row, _ := h.store.GetDatabaseEndpointForRole(ctx, endpointProject, domain.DBEndpointRoleReader)
	delete(suspended, "org1")
	if err := step.Restore(ctx, endpointProject); err != nil {
		t.Fatal(err)
	}
	up, _ := h.kube.PublicDBServiceExists(ctx, endpointNamespace, domain.DBReadAddressServiceName(h.instance.Infra, h.instance.DBType))
	if row.Port != old || !up {
		t.Fatalf("port %d before, %d in the suspension; open after the release: %t", old, row.Port, up)
	}
}

type suspendingKube struct {
	*k8s.MockClient
	suspend func()
	after   bool
	last    bool
	primary string
	asked   int
}

func (k *suspendingKube) PublicDBServiceExists(ctx context.Context, ns, name string) (bool, error) {
	if name == k.primary {
		if k.asked++; k.asked == 2 && k.last {
			k.suspend()
		}
	}
	return k.MockClient.PublicDBServiceExists(ctx, ns, name)
}

func (k *suspendingKube) EnsurePublicDBService(ctx context.Context, ns string, spec k8s.PublicDBServiceSpec) error {
	if !k.after && !k.last {
		k.suspend()
	}
	err := k.MockClient.EnsurePublicDBService(ctx, ns, spec)
	if k.after {
		k.suspend()
	}
	return err
}
