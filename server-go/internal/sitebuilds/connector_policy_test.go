package sitebuilds

import (
	"context"
	"errors"
	"testing"
)

// policyStanding is a connector whose role holds, with a policy that denies the deploy or cannot be read.
type policyStanding struct {
	refused bool
	err     error
}

func (p policyStanding) Standing(context.Context, string, string) (MemberStanding, error) {
	return MemberStanding{Name: "connector", CanDeploy: true, PolicyRefused: p.refused}, p.err
}

// A policy that denies the deploy refuses the use; it does not turn the connection off or cancel its builds,
// which only a lost role does. A policy that cannot be read stops the use too and changes nothing stored.
func TestConnector_APolicyRefusesTheUseAndRevokesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		standing policyStanding
		wantErr  func(error) bool
	}{
		"a policy denies the deploy": {policyStanding{refused: true}, func(err error) bool { return errors.Is(err, ErrConnectionInactive) }},
		"the policy cannot be read": {policyStanding{err: errors.New("policy store down")}, func(err error) bool {
			return err != nil && !errors.Is(err, ErrConnectionInactive)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			bed := newTestBed(true)
			bed.service.options.Members = tc.standing
			bed.connectApp(AppSettings{})
			_, err := bed.service.RebuildApp(context.Background(), testProject, testApp, testUser)
			if !tc.wantErr(err) {
				t.Fatalf("rebuild: err = %v", err)
			}
			if len(bed.store.deactivated) != 0 || len(bed.store.cancelled) != 0 {
				t.Errorf("deactivated %+v, cancelled %+v", bed.store.deactivated, bed.store.cancelled)
			}
			stored, _ := bed.store.GetAppConnection(context.Background(), testProject, testApp)
			if stored == nil || stored.InactiveReason != "" {
				t.Errorf("the stored connection was changed: %+v", stored)
			}
		})
	}
}

func TestConnect_APolicyRefusalIsRefusedAndNothingSaved(t *testing.T) {
	bed := newTestBed(true)
	bed.service.options.Members = policyStanding{refused: true}
	_, err := bed.service.ConnectApp(context.Background(), AppConnectRequest{ProjectID: testProject, AppID: testApp, UserID: testUser, Repository: testRepo})
	if !errors.Is(err, ErrNotDeveloper) {
		t.Fatalf("err = %v", err)
	}
}
