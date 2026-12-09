package middleware

import (
	"context"
	"database/sql/driver"
	"errors"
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
