package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// EXC-1198: a create that was accepted and then found the room gone says there is no room; the row holds our
// sentence alone, which the customer is shown, not the pipeline's wrapping.
func TestAFailedCreateRecordsItsRefusalInOurWords(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	for name, tc := range map[string]struct {
		cause error
		want  string
	}{
		"room gone":       {&storagebudget.ExceededError{}, domain.MsgNoRoomForDatabase},
		"no server holds": {ErrNotEnoughCapacity, domain.MsgNoRoomForDatabase},
		"count failed":    {storagebudget.ErrCountFailed, storagebudget.ErrCountFailed.Error()},
		"anything else":   {errors.New("boom"), "deploy cluster CRD: boom"},
	} {
		pc := provisioner.NewProvisionContext(nil, nil)
		pc.SetStage(domain.StageCRDDeployment)
		inst := &domain.DatabaseInstance{}
		svc.recordProvisionFailure(context.Background(), inst, domain.ProvisioningRequest{},
			pc.Fail(fmt.Errorf("deploy cluster CRD: %w", tc.cause)), pc)
		if inst.FailureReason != tc.want {
			t.Errorf("%s: %q", name, inst.FailureReason)
		}
	}
	if kind := domain.ClassifyFailure(domain.MsgNoRoomForDatabase); kind != domain.FailureNoCapacity {
		t.Errorf("kind %q", kind)
	}
}
