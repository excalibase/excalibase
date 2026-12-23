package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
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
		"count failed":    {storagebudget.ErrCountFailed, domain.MsgSpaceUncheckedForDatabase},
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

// A failed add of a database leaves the project, its apps included: the customer is never told to delete it
// and never told that nothing was changed when a database was left behind. Nor is a failed create, which can
// be retried (EXC-1203) and may already hold apps.
func TestNoRefusalAdvisesDeletingAProject(t *testing.T) {
	for _, stored := range []string{ownRefusal(storagebudget.ErrExceeded), ownRefusal(storagebudget.ErrCountFailed), ownRefusal(storagebudget.ErrBudgetBusy)} {
		added := domain.ForAddedDatabase(stored)
		if added == stored || strings.Contains(strings.ToLower(added+stored), "delete") {
			t.Errorf("create reads %q, add reads %q", stored, added)
		}
		if strings.Contains(stored+added, "Nothing was changed") {
			t.Errorf("says nothing was changed: %q %q", stored, added)
		}
		if got := domain.ForAddedDatabase(stored + purgeWaitingNote); got != added+purgeWaitingNote {
			t.Errorf("with the purge note: %q", got)
		}
	}
	if got := domain.ForAddedDatabase("boom"); got != "boom" {
		t.Errorf("another failure reads %q", got)
	}
}

// The rollback log names the stored reason, and both the retry and the backup purge match by it: the row keeps
// it as it was, only the answer is worded for an add.
func TestAFailedAddKeepsTheReasonItsRollbackLogNames(t *testing.T) {
	svc, _, _ := setupProvisioningTest(t)
	for name, fail := range map[string]provisionFailureHandler{"into the stub": svc.handleAddDatabaseFailure, "beside another": svc.handleContainerAddFailure} {
		pc := provisioner.NewProvisionContext(nil, nil)
		inst := &domain.DatabaseInstance{Namespace: "org-p"}
		cleanup := removeDatabaseCleanup(inst.Namespace)
		pc.RegisterCleanup(cleanup, func(context.Context) error { return errors.New("still there") })
		resp := fail(context.Background(), inst, domain.ProvisioningRequest{}, pc.Fail(&storagebudget.ExceededError{}), pc)
		if !strings.HasPrefix(resp.FailureReason, domain.MsgNoRoomForAddedDatabase) {
			t.Errorf("%s: answers %q", name, resp.FailureReason)
		}
		if !strings.HasPrefix(inst.FailureReason, domain.MsgNoRoomForDatabase) || !failedCleanupOf(inst, cleanup) {
			t.Errorf("%s: the row holds %q, which its rollback log no longer names", name, inst.FailureReason)
		}
	}
}

// A second database that finds no room says so for an add, to the caller and on the project.
func TestASecondDatabaseWithNoRoomReadsTheAddSentence(t *testing.T) {
	svc, _, mock, container := containerService(t)
	addToContainer(t, svc, container)
	mock.CRDError = &storagebudget.ExceededError{}

	second, err := svc.AddContainerDatabase(context.Background(), container, testUser1, namedPostgres("second"))

	if err != nil || second.FailureReason != domain.MsgNoRoomForAddedDatabase {
		t.Fatalf("answer %+v %v", second, err)
	}
	kept, _ := svc.containers.FindProject(context.Background(), container)
	if kept == nil || kept.AddFailureReason != domain.MsgNoRoomForAddedDatabase {
		t.Fatalf("project %+v", kept)
	}
}

// A restore that could not count the room says so in that sentence, not the generic one.
func TestARestoreSaysTheRoomCouldNotBeCounted(t *testing.T) {
	if got := publicRestoreFailure(fmt.Errorf("check the room: %w", storagebudget.ErrCountFailed)); got != storagebudget.ErrCountFailed.Error() {
		t.Errorf("reads %q", got)
	}
}
