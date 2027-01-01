package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// suspendedCloseTimeout bounds closing a port that was opened while its owner was being suspended.
const suspendedCloseTimeout = time.Minute

func (s *DBEndpointService) publishServicesWith(ctx context.Context, inst *domain.DatabaseInstance, port, mongoPort int, policy sourcePolicy, strictIPv6 bool) error {
	return s.closeIfSuspended(ctx, inst, s.writeServices(ctx, inst, port, mongoPort, policy, strictIPv6), s.closeEveryPort)
}

// closeEveryPort takes down what writeServices writes: the read address, when there is one, and the database's own.
func (s *DBEndpointService) closeEveryPort(ctx context.Context, inst *domain.DatabaseInstance) error {
	return errors.Join(s.deleteReaderService(ctx, inst), s.deleteObserved(ctx, inst))
}

func (s *DBEndpointService) deleteReaderService(ctx context.Context, inst *domain.DatabaseInstance) error {
	name := domain.DBReadAddressServiceName(inst.Infra, inst.DBType)
	for _, service := range []string{name, name + ipv6ServiceSuffix} {
		if err := s.kube.DeletePublicDBService(ctx, inst.Namespace, service); err != nil {
			return fmt.Errorf("withdraw database read address: %w", err)
		}
		if err := s.awaitServiceGone(ctx, inst.Namespace, service); err != nil {
			return err
		}
	}
	return nil
}

// portStanding is the one answer to whose standing counts for a project's public port: that of its organisation's owner,
// as for the suspension that closes the port and the release that opens it. The account that made the project does not
// count: its suspension closes no port in somebody else's organisation, and its release would open none. A platform admin
// gets the same answer as everybody: an admin may work on the project, but only the release opens its port (EXC-1564).
func (s *DBEndpointService) portStanding(ctx context.Context, projectID string) error {
	return s.orgGuard.CheckServingFresh(ctx, projectID)
}

// mayChangePort lets a platform admin also change the settings of a closed port; they are kept for the release.
func (s *DBEndpointService) mayChangePort(ctx context.Context, projectID string) error {
	return s.orgGuard.CheckServingFreshUnlessAdmin(ctx, projectID)
}

// publishUnlessSuspended brings the project's public Services back and says whether its port is open. A suspended
// owner's port stays closed, which is no failure of the caller: the release opens it as it is recorded by then.
func publishUnlessSuspended(ctx context.Context, endpoints PublicEndpointReconciler, inst *domain.DatabaseInstance) (open bool, err error) {
	err = endpoints.Publish(ctx, inst)
	if errors.Is(err, orgguard.ErrOrgSuspended) {
		return false, endpoints.Withdraw(ctx, inst)
	}
	return err == nil, err
}

// closeIfSuspended asks for the owner's standing again once a port was written, and closes it if that changed
// meanwhile: the suspension closes the port without the project's lease, perhaps before the port was there.
func (s *DBEndpointService) closeIfSuspended(ctx context.Context, inst *domain.DatabaseInstance, written error, closePort func(context.Context, *domain.DatabaseInstance) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), suspendedCloseTimeout)
	defer cancel()
	err := s.portStanding(ctx, inst.ProjectID)
	switch {
	case err == nil:
		return written
	case errors.Is(err, orgguard.ErrOrgSuspended):
		return errors.Join(err, closePort(ctx, inst))
	default:
		return errors.Join(written, err)
	}
}
