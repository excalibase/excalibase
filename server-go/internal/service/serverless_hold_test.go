package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type fakeHolder struct {
	calls    []string
	changed  bool
	err      error
	released int
}

func (f *fakeHolder) Hold(_ context.Context, namespace, cluster, projectID, owner string) (func(), bool, error) {
	f.calls = append(f.calls, namespace+"/"+cluster+"/"+projectID+"/"+owner)
	if f.err != nil {
		return nil, false, f.err
	}
	return func() { f.released++ }, f.changed, nil
}

func TestHoldAwakeRestartsTheWatchersOfAWokenDatabaseOnly(t *testing.T) {
	inst := &domain.DatabaseInstance{ProjectID: "abc", Namespace: "ns", DBType: domain.PostgreSQL}
	inst.Infra = domain.NewInfraNames("abc")
	for name, tc := range map[string]struct {
		changed  bool
		restarts int
	}{"woken": {true, 1}, "awake": {false, 0}} {
		t.Run(name, func(t *testing.T) {
			holder := &fakeHolder{changed: tc.changed}
			restarts := 0
			s := &ProvisioningService{}
			s.SetAwakeHolder(holder)
			s.restartWatchers = func(context.Context, *domain.DatabaseInstance) error { restarts++; return errors.New("realtime only") }
			release, err := s.holdAwake(context.Background(), inst, OperationUpgrade)
			if err != nil {
				t.Fatal(err)
			}
			release()
			if restarts != tc.restarts || holder.released != 1 || len(holder.calls) != 1 || holder.calls[0] != "ns/abc-postgres/abc/version upgrade" {
				t.Fatalf("restarts %d, released %d, calls %v", restarts, holder.released, holder.calls)
			}
		})
	}
}

func TestHoldAwakeFailsWhenTheDatabaseDoesNotWake(t *testing.T) {
	s := &ProvisioningService{}
	down := errors.New("no room")
	s.SetAwakeHolder(&fakeHolder{err: down})
	_, err := s.holdAwake(context.Background(), &domain.DatabaseInstance{ProjectID: "abc", DBType: domain.PostgreSQL, Infra: domain.NewInfraNames("abc")}, OperationUpgrade)
	if !errors.Is(err, down) {
		t.Fatalf("got %v", err)
	}
}

func TestHoldAwakeWithoutAPoolOrOnAnotherEngineDoesNothing(t *testing.T) {
	holder := &fakeHolder{}
	without, mysql := &ProvisioningService{}, &ProvisioningService{}
	mysql.SetAwakeHolder(holder)
	for _, s := range []*ProvisioningService{without, mysql} {
		release, err := s.holdAwake(context.Background(), &domain.DatabaseInstance{ProjectID: "abc", DBType: domain.MySQL}, OperationUpgrade)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	if len(holder.calls) != 0 {
		t.Fatalf("held a MySQL database: %v", holder.calls)
	}
}
