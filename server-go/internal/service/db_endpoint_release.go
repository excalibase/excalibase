package service

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Release is the teardown step: the Service goes, the port goes into
// quarantine and the row goes. Idempotent, because a teardown that failed
// part way is retried from the top.
func (s *DBEndpointService) Release(ctx context.Context, inst *domain.DatabaseInstance) error {
	if s != nil && inst != nil {
		if err := s.forgetSourceAllowList(ctx, inst.ProjectID); err != nil {
			return err
		}
		if err := s.forgetBans(ctx, inst.ProjectID); err != nil {
			return err
		}
	}
	if s.inert(inst) {
		return nil
	}
	if err := s.deleteObserved(ctx, inst); err != nil && !s.namespaceGone(ctx, inst.Namespace) {
		return err
	}
	if err := s.releasePorts(ctx, inst); err != nil {
		return err
	}
	if err := s.clearIsolationRecord(ctx, inst.ProjectID); err != nil {
		return err
	}
	if err := s.retireIPv6(ctx, inst); err != nil {
		return err
	}
	return s.endpoints.DeleteDatabaseEndpoint(ctx, inst.ProjectID)
}

// namespaceGone reports a namespace confirmed absent: nothing in it can still
// answer, and calls into it are refused because the RoleBinding went with it.
func (s *DBEndpointService) namespaceGone(ctx context.Context, namespace string) bool {
	exists, err := s.kube.NamespaceExists(ctx, namespace)
	return err == nil && !exists
}
