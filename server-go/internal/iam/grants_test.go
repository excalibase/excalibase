package iam

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

type fakeGrantSource struct {
	attachments []Attachment
	attachErr   error
	documents   map[string]string
	loads       int
}

func (f *fakeGrantSource) Attachments(_ context.Context, _, _ string) ([]Attachment, error) {
	return f.attachments, f.attachErr
}

func (f *fakeGrantSource) PolicyDocument(_ context.Context, _, id string, _ int) ([]byte, error) {
	f.loads++
	document, found := f.documents[id]
	if !found {
		return nil, errors.New("no such policy version")
	}
	return []byte(document), nil
}

func TestLoadGrantsBuildsManagedAndCustomGrants(t *testing.T) {
	source := &fakeGrantSource{
		attachments: []Attachment{
			{Managed: "ViewerAccess", Scope: ScopeAll},
			{CustomID: "pol-1", Version: 3, Scope: ProjectScope("prj-a")},
		},
		documents: map[string]string{"pol-1": allowAppDeploy},
	}
	grants, err := LoadGrants(context.Background(), source, NewCache(0), "org-1", "usr-1")
	if err != nil || len(grants) != 2 {
		t.Fatalf("grants %d, err %v", len(grants), err)
	}
	if grants[0].Policy.ID() != "ViewerAccess" || grants[0].Scope != ScopeAll {
		t.Errorf("managed grant: %+v", grants[0])
	}
	if grants[1].Policy.ID() != "pol-1" || grants[1].Policy.Version() != 3 || grants[1].Scope != "project/prj-a" {
		t.Errorf("custom grant: %+v", grants[1])
	}
	if !Decide(grants, authz.AppDeploy, "project/prj-a/app/x").Allowed {
		t.Error("the loaded custom policy does not allow what its document says")
	}
}

func TestLoadGrantsOfAPrincipalWithNoAttachmentsIsEmptyNotAnError(t *testing.T) {
	grants, err := LoadGrants(context.Background(), &fakeGrantSource{}, NewCache(0), "org-1", "usr-1")
	if err != nil || len(grants) != 0 {
		t.Errorf("grants %v, err %v", grants, err)
	}
}

func TestLoadGrantsRefusesWhatItCannotUse(t *testing.T) {
	cases := map[string]fakeGrantSource{
		"unknown managed policy": {attachments: []Attachment{{Managed: "RootAccess", Scope: ScopeAll}}},
		"both kinds":             {attachments: []Attachment{{Managed: "ViewerAccess", CustomID: "pol-1", Version: 1, Scope: ScopeAll}}},
		"neither kind":           {attachments: []Attachment{{Scope: ScopeAll}}},
		"policy row missing":     {attachments: []Attachment{{CustomID: "pol-9", Version: 1, Scope: ScopeAll}}},
		"stored document broken": {attachments: []Attachment{{CustomID: "pol-1", Version: 1, Scope: ScopeAll}}, documents: map[string]string{"pol-1": `{"version":2}`}},
		"deny flag disagrees":    {attachments: []Attachment{{CustomID: "pol-1", Version: 1, Scope: ScopeAll, DenyBearing: true}}, documents: map[string]string{"pol-1": allowAppDeploy}},
		"read failed":            {attachErr: errors.New("connection refused")},
	}
	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			grants, err := LoadGrants(context.Background(), &source, NewCache(0), "org-1", "usr-1")
			if err == nil || grants != nil {
				t.Errorf("grants %v, err %v: a grant that cannot be used must be an error, never a smaller list", grants, err)
			}
		})
	}
}

func TestLoadGrantsNeverServesOneOrgsPolicyToAnother(t *testing.T) {
	cache := NewCache(0)
	first := &fakeGrantSource{attachments: []Attachment{{CustomID: "pol-1", Version: 1, Scope: ScopeAll}}, documents: map[string]string{"pol-1": allowEverything}}
	if _, err := LoadGrants(context.Background(), first, cache, "org-1", "usr-1"); err != nil {
		t.Fatal(err)
	}
	second := &fakeGrantSource{attachments: []Attachment{{CustomID: "pol-1", Version: 1, Scope: ScopeAll, DenyBearing: true}}, documents: map[string]string{"pol-1": denyAllApp}}
	grants, err := LoadGrants(context.Background(), second, cache, "org-2", "usr-1")
	if err != nil || Decide(grants, authz.AppDeploy, "project/prj-a/app/x").Allowed {
		t.Errorf("org-2 got org-1's policy: %v %v", grants, err)
	}
}

func TestLoadGrantsCompilesAPolicyVersionOnce(t *testing.T) {
	source := &fakeGrantSource{
		attachments: []Attachment{{CustomID: "pol-1", Version: 1, Scope: ScopeAll}},
		documents:   map[string]string{"pol-1": allowAppDeploy},
	}
	cache := NewCache(0)
	for range 3 {
		if _, err := LoadGrants(context.Background(), source, cache, "org-1", "usr-1"); err != nil {
			t.Fatal(err)
		}
	}
	if source.loads != 1 {
		t.Errorf("document read %d times, want once per version", source.loads)
	}
}
