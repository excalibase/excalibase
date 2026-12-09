package iam

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// accountSource answers for a service account with the same document store as a person's.
type accountSource struct {
	fakeGrantSource
	asked []string
}

func (a *accountSource) ServiceAccountAttachments(_ context.Context, orgID, accountID string) ([]Attachment, error) {
	a.asked = append(a.asked, orgID+"/"+accountID)
	return a.attachments, a.attachErr
}

func TestLoadServiceAccountGrantsBuildsTheGrantsOfAPerson(t *testing.T) {
	source := &accountSource{fakeGrantSource: fakeGrantSource{
		attachments: []Attachment{
			{Managed: "ViewerAccess", Scope: ScopeAll},
			{CustomID: "pol-1", Version: 2, Scope: ProjectScope("prj-a")},
		},
		documents: map[string]string{"pol-1": allowAppDeploy},
	}}
	grants, err := LoadServiceAccountGrants(context.Background(), source, NewCache(0), "org-1", "sa-1")
	if err != nil || len(grants) != 2 {
		t.Fatalf("grants %d, err %v", len(grants), err)
	}
	if source.asked[0] != "org-1/sa-1" {
		t.Errorf("asked for %v", source.asked)
	}
	if !Decide(grants, authz.AppDeploy, "project/prj-a/app/x").Allowed {
		t.Error("the loaded custom policy does not allow what its document says")
	}
}

func TestLoadServiceAccountGrantsWithNoAttachmentsIsEmpty(t *testing.T) {
	grants, err := LoadServiceAccountGrants(context.Background(), &accountSource{}, NewCache(0), "org-1", "sa-1")
	if err != nil || len(grants) != 0 {
		t.Errorf("grants %v, err %v", grants, err)
	}
}

func TestLoadServiceAccountGrantsIsAllOrNothing(t *testing.T) {
	cases := map[string]accountSource{
		"unknown managed policy": {fakeGrantSource: fakeGrantSource{attachments: []Attachment{{Managed: "ViewerAccess", Scope: ScopeAll}, {Managed: "RootAccess", Scope: ScopeAll}}}},
		"policy row missing":     {fakeGrantSource: fakeGrantSource{attachments: []Attachment{{CustomID: "pol-9", Version: 1, Scope: ScopeAll}}}},
		"read failed":            {fakeGrantSource: fakeGrantSource{attachErr: errors.New("connection refused")}},
	}
	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			grants, err := LoadServiceAccountGrants(context.Background(), &source, NewCache(0), "org-1", "sa-1")
			if err == nil || grants != nil {
				t.Errorf("grants %v, err %v", grants, err)
			}
		})
	}
}
