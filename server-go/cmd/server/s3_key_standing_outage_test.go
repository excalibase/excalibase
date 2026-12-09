package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

type outageUsers struct{ user *domain.User }

func (outageUsers) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	return nil, nil
}

func (u outageUsers) FindUserByID(context.Context, string) (*domain.User, error) { return u.user, nil }

// While the membership store is down the creator's standing is an error the S3 key service retries, so no key
// is revoked; the same creator, once the store answers, keeps the key, and one who left loses it.
func TestS3KeyStanding_AMembershipOutageIsNotALostRole(t *testing.T) {
	const org, project, creator = "org-s3", "proj-s3", "usr-s3"
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: project, OrgID: org})
	orgs := fakestore.NewOrgs()
	orgs.AddMember(org, creator, domain.OrgRoleDeveloper)
	standing := s3KeyStanding{members: custommw.DeployTokenStanding{
		Users: outageUsers{&domain.User{ID: creator, Role: "user", Active: true}}, Instances: instances, Orgs: orgs}}

	orgs.Err = storage.ErrPoolBusy
	if usable, err := standing.CanUse(context.Background(), creator, project); !storage.IsUnavailable(err) || usable {
		t.Fatalf("during the outage: %v, %v; want an unavailable error", usable, err)
	}
	orgs.Err = nil
	if usable, err := standing.CanUse(context.Background(), creator, project); err != nil || !usable {
		t.Fatalf("after the outage: %v, %v; want the key kept", usable, err)
	}
	delete(orgs.Members[org], creator)
	if usable, err := standing.CanUse(context.Background(), creator, project); err != nil || usable {
		t.Fatalf("a creator who left: %v, %v; want the key lost", usable, err)
	}
}
