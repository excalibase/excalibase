package handler

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// deleteResponse reports the deletion and, when the project's backups were
// kept, the object-store prefix they remain under. The platform has no
// endpoint that lists or purges the backups of a project whose record is
// gone, so handing the caller the prefix is the only way they can still find
// them. See OPERATOR.md, "Backups retained after a project is deleted".
func (h *ProvisioningHandler) deleteResponse(projectID string, inst *domain.DatabaseInstance) map[string]interface{} {
	resp := map[string]interface{}{projectParam: projectID, statusKey: "DELETED"}
	if inst == nil || inst.DeletionDeleteBackups {
		return resp
	}
	if prefix, ok := h.svc.RetainedBackupPrefix(inst); ok {
		resp["retainedBackupPrefix"] = prefix
		resp["retainedBackupsNote"] = "the project's backups were kept and are no longer reachable through this API; " +
			fmt.Sprintf("they remain in the platform's object store under the prefix above until they are purged "+
				"%d days after the deletion", int(service.RetainedBackupPeriod.Hours()/24))
	}
	return resp
}
