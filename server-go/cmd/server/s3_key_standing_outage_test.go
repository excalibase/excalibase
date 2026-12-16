package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type outageUsers struct{ user *domain.User }

func (outageUsers) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	return nil, nil
}

func (u outageUsers) FindUserByID(context.Context, string) (*domain.User, error) { return u.user, nil }

// While the policies cannot be read the creator's standing is an error the S3 key service retries, so no key
// is revoked; the same creator, once they can be read, keeps the key, and one who left loses it.
func TestS3KeyStanding_APolicyOutageIsNotALostRole(t *testing.T) {
	const org, project, creator = "org-s3", "proj-s3", "usr-s3"
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: project, OrgID: org})
	checker := fakepolicy.Checker{creator: fakepolicy.Unreadable()}
	standing := s3KeyStanding{members: custommw.DeployTokenStanding{
		Users: outageUsers{&domain.User{ID: creator, Role: "user", Active: true}}, Instances: instances, Orgs: fakestore.NewOrgs(),
		Policies: checker}}

	if usable, err := standing.CanUse(context.Background(), creator, project); err == nil || usable || errors.Is(err, s3keys.ErrStandingHeld) {
		t.Fatalf("during the outage: %v, %v; want an error that is neither a no nor a hold", usable, err)
	}
	checker[creator] = fakepolicy.Allow(authz.SiteDeploy)
	if usable, err := standing.CanUse(context.Background(), creator, project); err != nil || !usable {
		t.Fatalf("after the outage: %v, %v; want the key kept", usable, err)
	}
	delete(checker, creator)
	if usable, err := standing.CanUse(context.Background(), creator, project); err != nil || usable {
		t.Fatalf("a creator who left: %v, %v; want the key lost", usable, err)
	}
}

// A creator the policies say no to is held: the S3 key service refuses the key without revoking it, and a
// creator with no attachment is a lost membership.
func TestS3KeyStanding_APolicyNoIsHeldNotLost(t *testing.T) {
	const org, project, creator = "org-s3", "proj-s3", "usr-s3"
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: project, OrgID: org})
	users := outageUsers{&domain.User{ID: creator, Role: "user", Active: true}}
	checker := fakepolicy.Checker{creator: fakepolicy.Allow(authz.AppDeploy)}
	standing := s3KeyStanding{members: custommw.DeployTokenStanding{
		Users: users, Instances: instances, Orgs: fakestore.NewOrgs(), Policies: checker}}

	if usable, err := standing.CanUse(context.Background(), creator, project); !errors.Is(err, s3keys.ErrStandingHeld) || usable {
		t.Fatalf("a policy no: %v, %v; want held", usable, err)
	}
	delete(checker, creator)
	if usable, err := standing.CanUse(context.Background(), creator, project); err != nil || usable {
		t.Fatalf("no attachment: %v, %v; want a plain no, so the key is revoked", usable, err)
	}
}
