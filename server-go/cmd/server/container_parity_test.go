package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// parityStore is a platform store that can also read container parity.
type parityStore struct{ *poolStore }

func (parityStore) ContainerParity(context.Context) (domain.ContainerParity, error) {
	return domain.ContainerParity{}, nil
}

func TestContainerParityCheckIsScheduledOnlyWhereTheStoreCanRead(t *testing.T) {
	alerts := service.NewAlertingService(t.TempDir())

	if stop := startContainerParity(newPoolStore(t), alerts, nil); stop != nil {
		stop()
		t.Fatal("a store that cannot read parity has nothing to check")
	}
	stop := startContainerParity(parityStore{newPoolStore(t)}, alerts, nil)
	if stop == nil {
		t.Fatal("the parity check is not scheduled for a store that can read it")
	}
	stop()
}
