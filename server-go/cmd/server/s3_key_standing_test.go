package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

const (
	s3Org     = "org-s3"
	s3Project = "proj-s3-test"
	s3Creator = "usr-s3"
)

type s3Users struct{ users map[string]*domain.User }

func (u s3Users) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	return nil, nil
}

func (u s3Users) FindUserByID(_ context.Context, id string) (*domain.User, error) {
	return u.users[id], nil
}

func s3StandingWith(policy policyctx.ProjectPolicyOf, role string) s3KeyStanding {
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: s3Project, OrgID: s3Org})
	orgs := fakestore.NewOrgs()
	if role != "" {
		orgs.AddMember(s3Org, s3Creator, role)
	}
	users := s3Users{users: map[string]*domain.User{s3Creator: {ID: s3Creator, Role: "user", Active: true}}}
	return s3KeyStanding{members: custommw.DeployTokenStanding{Users: users, Instances: instances, Orgs: orgs, Policy: policy}}
}

func s3KeyOf(permissions s3keys.Permissions) *s3keys.Key {
	return &s3keys.Key{ProjectID: s3Project, CreatedBy: s3Creator, Permissions: permissions}
}

// A key is judged by the storage action it needs, and a policy refusal is not a lost role.
func TestS3KeyStanding_APolicyRefusesTheUseAndTheRoleStaysHeld(t *testing.T) {
	deny := func(denied authz.Action) policyctx.ProjectPolicyOf {
		return func(_ context.Context, _, _ string, action authz.Action) (bool, error) { return action != denied, nil }
	}
	for name, tc := range map[string]struct {
		policy  policyctx.ProjectPolicyOf
		key     *s3keys.Key
		refused bool
	}{
		"no policy source":                      {nil, s3KeyOf(s3keys.Permissions{Read: true, Write: true}), false},
		"write denied, a writing key":           {deny(authz.StorageWriteObjects), s3KeyOf(s3keys.Permissions{Read: true, Write: true}), true},
		"write denied, a read-only key":         {deny(authz.StorageWriteObjects), s3KeyOf(s3keys.Permissions{Read: true}), false},
		"read denied, a read-write key":         {deny(authz.StorageReadObjects), s3KeyOf(s3keys.Permissions{Read: true, Write: true}), true},
		"read denied, a write-only key":         {deny(authz.StorageReadObjects), s3KeyOf(s3keys.Permissions{Write: true}), false},
		"read denied, a read-only key":          {deny(authz.StorageReadObjects), s3KeyOf(s3keys.Permissions{Read: true}), true},
		"site deploy denied has no say on keys": {deny(authz.SiteDeploy), s3KeyOf(s3keys.Permissions{Read: true, Write: true}), false},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := s3StandingWith(tc.policy, domain.OrgRoleDeveloper).CanUse(context.Background(), tc.key)
			if err != nil || !got.MayKeep || got.PolicyRefused != tc.refused {
				t.Fatalf("standing %+v, %v; want the role held and refused=%v", got, err, tc.refused)
			}
		})
	}
}

func TestS3KeyStanding_AnUnreadablePolicyIsAnErrorAndALostRoleIsLost(t *testing.T) {
	unreadable := func(context.Context, string, string, authz.Action) (bool, error) {
		return false, policyctx.ErrUnreadable
	}
	key := s3KeyOf(s3keys.Permissions{Read: true})
	if _, err := s3StandingWith(unreadable, domain.OrgRoleDeveloper).CanUse(context.Background(), key); !errors.Is(err, policyctx.ErrUnreadable) {
		t.Fatalf("an unreadable policy: %v", err)
	}
	got, err := s3StandingWith(unreadable, "").CanUse(context.Background(), key)
	if err != nil || got.MayKeep || got.PolicyRefused {
		t.Fatalf("a creator who left: %+v, %v", got, err)
	}
}

// A key that reads and writes is refused when either use is, and a failed read of either is an error.
func TestS3KeyStanding_EveryActionTheKeyCoversIsAsked(t *testing.T) {
	key := s3KeyOf(s3keys.Permissions{Read: true, Write: true})
	for _, failing := range []authz.Action{authz.StorageReadObjects, authz.StorageWriteObjects} {
		policy := func(_ context.Context, _, _ string, action authz.Action) (bool, error) {
			if action == failing {
				return false, policyctx.ErrUnreadable
			}
			return true, nil
		}
		if _, err := s3StandingWith(policy, domain.OrgRoleDeveloper).CanUse(context.Background(), key); !errors.Is(err, policyctx.ErrUnreadable) {
			t.Errorf("%s unreadable: %v", failing, err)
		}
	}
}
