package middleware

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

// A membership store that cannot answer is an error the caller retries; only a real lost role is "cannot deploy".
func TestDeployTokenStandingIsAnErrorWhileTheMembershipStoreIsUnavailable(t *testing.T) {
	for name, outage := range map[string]error{
		"pool busy": storage.ErrPoolBusy,
		"bad conn":  driver.ErrBadConn,
		"deadline":  errors.Join(context.DeadlineExceeded, errors.New("read member")),
	} {
		t.Run(name, func(t *testing.T) {
			tokens, users := gateFixtures()
			instances := fakestore.NewInstances()
			instances.Create(&domain.DatabaseInstance{ProjectID: gateProject, OrgID: testOrg})
			orgs := fakestore.NewOrgs()
			orgs.AddMember(testOrg, gateCreator, domain.OrgRoleDeveloper)
			orgs.Err = outage
			standing := DeployTokenStanding{Users: users, Instances: instances, Orgs: orgs}

			member, err := standing.Standing(context.Background(), gateCreator, gateProject)
			if !storage.IsUnavailable(err) || member.CanDeploy {
				t.Errorf("connector standing = %+v, %v; want an unavailable error", member, err)
			}
			canDeploy, err := standing.CreatorCanDeploy(context.Background(), tokens.tokens[gateRawToken])
			if !storage.IsUnavailable(err) || canDeploy {
				t.Errorf("creator standing = %v, %v; want an unavailable error", canDeploy, err)
			}
		})
	}
}

var errSerialization = errors.New("ERROR: could not serialize access due to concurrent update (SQLSTATE 40001)")

// Only an absent member or an absent project is "cannot deploy"; any other failed read is an error nothing revokes on.
func TestDeployTokenStandingIsAnErrorOnAnyReadFailureThatIsNotAbsence(t *testing.T) {
	failures := map[string]error{
		"serialization failure": fmt.Errorf("org member not found: %w", errSerialization),
		"scan error":            fmt.Errorf("org member not found: %w", errors.New(`sql: Scan error on column index 4, name "email": converting NULL to string is unsupported`)),
		"missing infra names":   errors.New("instance has no infra names"),
	}
	for name, failure := range failures {
		for _, store := range []string{"membership", "project"} {
			t.Run(name+" in the "+store+" read", func(t *testing.T) { requireStandingError(t, failure, store == "membership") })
		}
	}
}

func requireStandingError(t *testing.T, failure error, inMembership bool) {
	t.Helper()
	tokens, users := gateFixtures()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: gateProject, OrgID: testOrg})
	orgs := fakestore.NewOrgs()
	orgs.AddMember(testOrg, gateCreator, domain.OrgRoleDeveloper)
	if inMembership {
		orgs.Err = failure
	} else {
		instances.Err = failure
	}
	standing := DeployTokenStanding{Users: users, Instances: instances, Orgs: orgs}

	member, err := standing.Standing(context.Background(), gateCreator, gateProject)
	if !errors.Is(err, failure) || member.CanDeploy {
		t.Errorf("connector standing = %+v, %v; want the read failure", member, err)
	}
	canDeploy, err := standing.CreatorCanDeploy(context.Background(), tokens.tokens[gateRawToken])
	if !errors.Is(err, failure) || canDeploy {
		t.Errorf("creator standing = %v, %v; want the read failure", canDeploy, err)
	}
}

func TestDeployTokenStandingOfAnAbsentMemberOrProjectIsNoErrorAndNoDeploy(t *testing.T) {
	_, users := gateFixtures()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: gateProject, OrgID: testOrg})
	orgs := fakestore.NewOrgs()
	orgs.Err = fmt.Errorf("org member not found: %w", sql.ErrNoRows)
	standing := DeployTokenStanding{Users: users, Instances: instances, Orgs: orgs}
	if member, err := standing.Standing(context.Background(), gateCreator, gateProject); err != nil || member.CanDeploy {
		t.Errorf("absent member = %+v, %v; want no deploy and no error", member, err)
	}
	if member, err := standing.Standing(context.Background(), gateCreator, "proj-nobody"); err != nil || member.CanDeploy {
		t.Errorf("absent project = %+v, %v; want no deploy and no error", member, err)
	}
}
