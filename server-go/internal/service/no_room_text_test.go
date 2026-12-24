package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// Waiting a few minutes makes no room for more copies or for a restore, so neither refusal says it does.
func TestARefusalForCopiesOrARestoreDoesNotAskToWait(t *testing.T) {
	for name, text := range map[string]string{
		"a plan or copy change": ErrPlanDoesNotFit.Error(),
		"too few machines":      (&NotEnoughNodesError{Instances: 3, Nodes: 2}).Error(),
		"a restore":             ErrNoRoomToRestore.Error(),
	} {
		if strings.Contains(text, "few minutes") || !strings.Contains(text, "support") {
			t.Errorf("%s reads %q", name, text)
		}
	}
}

// Every way a restore is refused for room reads as the restore's sentence and keeps its kind, so the
// status it is answered with does not change.
func TestARestoreRefusedForRoomSaysSoAsARestore(t *testing.T) {
	refusals := map[string]error{
		"cpu or memory":  ErrNotEnoughCapacity,
		"pod slots":      ErrNoPodSlots,
		"storage budget": &storagebudget.ExceededError{},
		"too few nodes":  &NotEnoughNodesError{Instances: 3, Nodes: 1},
	}
	for name, cause := range refusals {
		err := AsRestoreRefusal(cause)
		if !errors.Is(err, ErrNoRoomToRestore) || !errors.Is(err, cause) {
			t.Errorf("%s: %v lost its kind", name, err)
		}
		if got := publicRestoreFailure(err); got != domain.MsgNoRoomToRestore {
			t.Errorf("%s reads %q", name, got)
		}
	}
	other := errors.New("boom")
	if got := AsRestoreRefusal(other); got != other {
		t.Errorf("another failure was changed to %v", got)
	}
}

func TestRequireRestoreRoomAnswersInTheRestoresWords(t *testing.T) {
	svc, _, kube := setupProvisioningTest(t)
	kube.Capacity = k8s.ClusterCapacity{Nodes: []k8s.NodeCapacity{{Name: "n1"}}}

	err := svc.requireRestoreRoom(context.Background(), sourceInstance(), domain.Standard,
		config.TierConfig{Instances: 3, CPU: "1", Memory: "1Gi", StorageSize: "1Gi"})

	if !errors.Is(err, ErrNoRoomToRestore) {
		t.Fatalf("err = %v, want ErrNoRoomToRestore", err)
	}
}
