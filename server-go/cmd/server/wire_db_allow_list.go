package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
)

// newDBAllowListHandler starts without its service, which is wired once built.
func newDBAllowListHandler(sqlStore any) *handler.DBAllowListHandler {
	audit, _ := sqlStore.(interface {
		LogAudit(ctx context.Context, entry *domain.AuditEntry) error
	})
	return handler.NewDBAllowListHandler(nil, audit)
}
