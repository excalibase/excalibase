package middleware

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakepolicy"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
)

func creatorChecker(standing fakepolicy.Standing) fakepolicy.Checker {
	return fakepolicy.Checker{gateCreator: standing}
}

// A store that cannot answer is an error the caller retries; only a real lost standing is "cannot deploy".
func TestDeployTokenStandingIsAnErrorWhileTheStoresAreUnavailable(t *testing.T) {
	for name, outage := range map[string]error{
		"pool busy": storage.ErrPoolBusy,
		"bad conn":  driver.ErrBadConn,
		"deadline":  errors.Join(context.DeadlineExceeded, errors.New("read project")),
	} {
		t.Run(name, func(t *testing.T) {
			tokens, users := gateFixtures()
			instances := fakestore.NewInstances()
			instances.Create(&domain.DatabaseInstance{ProjectID: gateProject, OrgID: testOrg})
			instances.Err = outage
			standing := DeployTokenStanding{Users: users, Instances: instances, Orgs: fakestore.NewOrgs(),
				Policies: creatorChecker(fakepolicy.Allow(authz.SiteDeploy))}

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

// Unreadable policies are an error the caller retries, never a no that revokes a connection.
func TestDeployTokenStandingIsAnErrorWhileThePoliciesCannotBeRead(t *testing.T) {
	tokens, users := gateFixtures()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: gateProject, OrgID: testOrg})
	standing := DeployTokenStanding{Users: users, Instances: instances, Orgs: fakestore.NewOrgs(),
		Policies: creatorChecker(fakepolicy.Unreadable())}

	if member, err := standing.Standing(context.Background(), gateCreator, gateProject); err == nil || member.CanDeploy || member.Held {
		t.Errorf("connector standing = %+v, %v; want an error", member, err)
	}
	if canDeploy, err := standing.CreatorCanDeploy(context.Background(), tokens.tokens[gateRawToken]); err == nil || canDeploy {
		t.Errorf("creator standing = %v, %v; want an error", canDeploy, err)
	}
}

var errSerialization = errors.New("ERROR: could not serialize access due to concurrent update (SQLSTATE 40001)")

// Only an absent member or an absent project is "cannot deploy"; any other failed read is an error nothing revokes on.
func TestDeployTokenStandingIsAnErrorOnAnyProjectReadFailureThatIsNotAbsence(t *testing.T) {
	failures := map[string]error{
		"serialization failure": fmt.Errorf("project not found: %w", errSerialization),
		"scan error":            fmt.Errorf("project not found: %w", errors.New(`sql: Scan error on column index 4, name "email": converting NULL to string is unsupported`)),
		"missing infra names":   errors.New("instance has no infra names"),
	}
	for name, failure := range failures {
		t.Run(name, func(t *testing.T) {
			tokens, users := gateFixtures()
			instances := fakestore.NewInstances()
			instances.Create(&domain.DatabaseInstance{ProjectID: gateProject, OrgID: testOrg})
			instances.Err = failure
			standing := DeployTokenStanding{Users: users, Instances: instances, Orgs: fakestore.NewOrgs(),
				Policies: creatorChecker(fakepolicy.Allow(authz.SiteDeploy))}

			member, err := standing.Standing(context.Background(), gateCreator, gateProject)
			if !errors.Is(err, failure) || member.CanDeploy {
				t.Errorf("connector standing = %+v, %v; want the read failure", member, err)
			}
			canDeploy, err := standing.CreatorCanDeploy(context.Background(), tokens.tokens[gateRawToken])
			if !errors.Is(err, failure) || canDeploy {
				t.Errorf("creator standing = %v, %v; want the read failure", canDeploy, err)
			}
		})
	}
}

func TestDeployTokenStandingOfAnAbsentMemberOrProjectIsNoErrorAndNoDeploy(t *testing.T) {
	_, users := gateFixtures()
	instances := fakestore.NewInstances()
	instances.Create(&domain.DatabaseInstance{ProjectID: gateProject, OrgID: testOrg})
	orgs := fakestore.NewOrgs()
	orgs.Err = fmt.Errorf("org member not found: %w", sql.ErrNoRows)
	standing := DeployTokenStanding{Users: users, Instances: instances, Orgs: orgs, Policies: creatorChecker(fakepolicy.Outsider())}
	if member, err := standing.Standing(context.Background(), gateCreator, gateProject); err != nil || member.CanDeploy {
		t.Errorf("absent member = %+v, %v; want no deploy and no error", member, err)
	}
	if member, err := standing.Standing(context.Background(), gateCreator, "proj-nobody"); err != nil || member.CanDeploy {
		t.Errorf("absent project = %+v, %v; want no deploy and no error", member, err)
	}
}
