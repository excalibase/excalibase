package enforce

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

func listOf(t *testing.T, w *world, orgIDs ...string) policyctx.ProjectList {
	t.Helper()
	list, err := policyctx.ListPolicy(policyctx.With(context.Background(), newRequestReads(gateOver(w), keyPolicy{})), testUser, orgIDs)
	if err != nil || list == nil {
		t.Fatalf("list %v err %v", list, err)
	}
	return list
}

func TestList_ReadsTheGrantsOncePerOrgWhateverTheNumberOfProjects(t *testing.T) {
	w := &world{attachments: viewer()}
	list := listOf(t, w, testOrg)
	reads := w.reads.Load()
	for i := 0; i < 200; i++ {
		list.Allows(testOrg, "prj-"+string(rune('a'+i%26))+"aaaaaaaaaaa", "", authz.ProjectGet)
	}
	if got := w.reads.Load(); got != reads || reads != 1 {
		t.Errorf("reads %d after the list was built and %d after 200 projects, want one and the same", reads, got)
	}
}

func TestList_ADeciderForTheSameRequestReusesTheReadOfTheStanding(t *testing.T) {
	w := &world{attachments: viewer()}
	reads := newRequestReads(gateOver(w), keyPolicy{})
	if _, err := reads.ForList(context.Background(), testUser, []string{testOrg}); err != nil {
		t.Fatal(err)
	}
	if _, err := reads.ForList(context.Background(), testUser, []string{testOrg}); err != nil {
		t.Fatal(err)
	}
	if got := w.reads.Load(); got != 1 {
		t.Errorf("%d attachment reads for two lists in one request, want 1", got)
	}
}

func TestList_AViewerMaySeeTheProjectAndAScopedGrantOnlyItsOwn(t *testing.T) {
	if !listOf(t, &world{attachments: viewer()}, testOrg).Allows(testOrg, testContainer, "", authz.ProjectGet) {
		t.Error("a viewer may not get a project")
	}
	scoped := &world{attachments: []iam.Attachment{{Managed: "ViewerAccess", Scope: iam.ProjectScope(testContainer)}}}
	list := listOf(t, scoped, testOrg)
	if !list.Allows(testOrg, testContainer, "", authz.ProjectGet) || list.Allows(testOrg, "prj-bbbbbbbbbbbb", "", authz.ProjectGet) {
		t.Error("a grant on one project must list that project and no other")
	}
}

func TestList_AnOrgNotReadIsNoAndAFailedReadIsAnError(t *testing.T) {
	if listOf(t, &world{attachments: viewer()}, testOrg).Allows("org-other", testContainer, "", authz.ProjectGet) {
		t.Error("an org the list did not read allowed")
	}
	down := &world{attachments: viewer(), failGrants: errors.New("platform database down")}
	list, err := policyctx.ListPolicy(policyctx.With(context.Background(), newRequestReads(gateOver(down), keyPolicy{})), testUser, []string{testOrg})
	if !errors.Is(err, policyctx.ErrUnreadable) || list != nil {
		t.Errorf("list %v err %v, want ErrUnreadable and no list", list, err)
	}
}

func TestProjectAllows_IsThePoliciesAnswerForAPersonWithNoRequest(t *testing.T) {
	ctx := context.Background()
	gate := gateOver(&world{attachments: viewer()})
	if !gate.Enforcing(ctx) {
		t.Fatal("the gate is not enforcing with the flag on")
	}
	if allowed, err := gate.ProjectAllows(ctx, testUser, testContainer, authz.ProjectGet); !allowed || err != nil {
		t.Errorf("a viewer may get the project: %v %v", allowed, err)
	}
	if allowed, err := gate.ProjectAllows(ctx, testUser, testContainer, authz.ProjectDelete); allowed || err != nil {
		t.Errorf("a viewer may not delete it, and that is a plain no: %v %v", allowed, err)
	}
	if allowed, err := gateOver(&world{notAMember: true}).ProjectAllows(ctx, "someone-else", testContainer, authz.ProjectGet); allowed || err != nil {
		t.Errorf("an outsider: %v %v, want a plain no", allowed, err)
	}
}

func TestProjectAllows_AnUnreadableStoreIsAnErrorNeverANo(t *testing.T) {
	down := errors.New("platform database down")
	for name, w := range map[string]*world{
		"attachments": {attachments: viewer(), failGrants: down},
		"directory":   {attachments: viewer(), failReads: down},
	} {
		t.Run(name, func(t *testing.T) {
			if allowed, err := gateOver(w).ProjectAllows(context.Background(), testUser, testContainer, authz.ProjectGet); allowed || !errors.Is(err, policyctx.ErrUnreadable) {
				t.Errorf("%v %v, want ErrUnreadable", allowed, err)
			}
		})
	}
}

func TestEnforcingIsFalseWithTheFlagOff(t *testing.T) {
	if New(Options{Flags: features.NewStatic()}).Enforcing(context.Background()) {
		t.Error("enforcing with the flag off")
	}
}

const otherOrg = "org-2"

func keyListOf(w *world, orgIDs ...string) (policyctx.ProjectList, error) {
	reads := newRequestReads(gateOver(w), keyPolicy{id: testKeyPolicy, orgID: testOrg})
	return policyctx.ListPolicy(policyctx.With(context.Background(), reads), testUser, orgIDs)
}

func TestList_AKeyListsOnlyItsOwnOrgAndWhatBothPoliciesAllow(t *testing.T) {
	list, err := keyListOf(&world{attachments: owner(), keyDocument: []byte(deployOnly)}, testOrg, otherOrg)
	if err != nil {
		t.Fatal(err)
	}
	if !list.Allows(testOrg, testContainer, "", authz.ProjectGet) {
		t.Error("the key may not list the project its policy names")
	}
	if list.Allows(otherOrg, testContainer, "", authz.ProjectGet) {
		t.Error("the key lists a project of an org it does not work in")
	}
	if list.Allows(testOrg, "prj-bbbbbbbbbbbb", "", authz.ProjectGet) {
		t.Error("the key lists a project its policy does not name")
	}
	if list.Allows(testOrg, testContainer, "", authz.ProjectDelete) {
		t.Error("the key's list allows an action its policy does not")
	}
	viewerKey, err := keyListOf(&world{attachments: viewer(), keyDocument: []byte(deployOnly)}, testOrg)
	if err != nil {
		t.Fatal(err)
	}
	if viewerKey.Allows(testOrg, testContainer, "", authz.AppDeploy) {
		t.Error("the key's policy widened its owner's: a viewer's key may deploy")
	}
}

func TestList_AKeyPolicyThatCannotBeReadIsAnErrorAndAnotherOrgsListReadsNoPolicy(t *testing.T) {
	if list, err := keyListOf(&world{attachments: owner()}, testOrg); !errors.Is(err, policyctx.ErrUnreadable) || list != nil {
		t.Errorf("list %v err %v, want ErrUnreadable and no list", list, err)
	}
	w := &world{attachments: owner()}
	list, err := keyListOf(w, otherOrg)
	if err != nil || list.Allows(otherOrg, testContainer, "", authz.ProjectGet) {
		t.Errorf("a list of only another org: err %v, want an empty answer and no read", err)
	}
	if reads := w.reads.Load(); reads != 0 {
		t.Errorf("%d reads for an org the key does not work in, want none", reads)
	}
}
