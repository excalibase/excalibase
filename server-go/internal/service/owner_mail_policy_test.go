package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

type policyOwnerList struct {
	addresses []string
	err       error
}

func (p policyOwnerList) PolicyOwnerAddresses(context.Context, string) ([]string, error) {
	return p.addresses, p.err
}

func ownerPolicy(on bool, owners policyOwnerList) *membership.OwnerPolicy {
	return &membership.OwnerPolicy{Enforcing: func(context.Context) bool { return on }, Owners: owners}
}

var rowOwnerOnly = memberList{members: []*domain.OrgMember{{Role: "owner", Email: "row-owner@example.test"}}}

func TestCrashStopMail_WhilePoliciesDecideGoesToThePolicyOwners(t *testing.T) {
	inst, app, suspension := stoppedFixture()
	sender := &sentMail{}
	mail := NewCrashStopMail(rowOwnerOnly, sender, "a@b.test", "", "").WithOwnerPolicy(ownerPolicy(true, policyOwnerList{addresses: []string{"policy-owner@example.test"}}))
	mail.AppStopped(context.Background(), inst, app, suspension)
	if len(sender.messages) != 1 || len(sender.messages[0].To) != 1 || sender.messages[0].To[0] != "policy-owner@example.test" {
		t.Fatalf("%+v, want one mail to the policy owner and none to the owner row", sender.messages)
	}

	sender = &sentMail{}
	NewCrashStopMail(rowOwnerOnly, sender, "a@b.test", "", "").WithOwnerPolicy(ownerPolicy(true, policyOwnerList{err: errors.New("down")})).
		AppStopped(context.Background(), inst, app, suspension)
	if len(sender.messages) != 0 {
		t.Errorf("unreadable policies must send nothing, not a mail to a guessed list: %+v", sender.messages)
	}
}

func TestCrashStopMail_WithTheFlagOffGoesToTheOwnerRows(t *testing.T) {
	inst, app, suspension := stoppedFixture()
	sender := &sentMail{}
	NewCrashStopMail(rowOwnerOnly, sender, "a@b.test", "", "").WithOwnerPolicy(ownerPolicy(false, policyOwnerList{addresses: []string{"policy-owner@example.test"}})).
		AppStopped(context.Background(), inst, app, suspension)
	if len(sender.messages) != 1 || sender.messages[0].To[0] != "row-owner@example.test" {
		t.Fatalf("%+v, want the owner row", sender.messages)
	}
}

func TestCodeLoadStopMail_WhilePoliciesDecideGoesToThePolicyOwners(t *testing.T) {
	sender := &sentMail{}
	orgs := projectOrgs{subject: behaviour.Subject{OrgID: "org-1"}, found: true}
	mail := NewCodeLoadStopMail(rowOwnerOnly, orgs, sender, SuspensionMailConfig{From: "a@b.test"}, "", func(context.Context) bool { return true }).
		WithOwnerPolicy(ownerPolicy(true, policyOwnerList{addresses: []string{"policy-owner@example.test"}}))
	mail.AppStoppedForCode(context.Background(), &apphost.App{ID: "a", Name: "web", ProjectID: "p"}, []string{"LD_PRELOAD"})
	if len(sender.messages) != 1 || sender.messages[0].To[0] != "policy-owner@example.test" {
		t.Fatalf("%+v, want the policy owner", sender.messages)
	}
}
