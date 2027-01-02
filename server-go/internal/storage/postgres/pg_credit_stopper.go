package postgres

import (
	"context"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// creditsNames are the names of an app's stopper that leave it to credit (EXC-1608): credit's own, and none at all,
// which is a stop of a server older than the name. Any other says that credit meant to stop the app and somebody else did.
var creditsNames = []string{"", string(apphost.StopByCredit)}

func stoppedForCredit(stopper string) bool { return slices.Contains(creditsNames, stopper) }

// recordStoppedSQL spells out planbudget.OrgAppsFrom and AppOrgID, as the queries beside it do.
const recordStoppedSQL = `
	INSERT INTO credit_paused_services (org_id, kind, project_id, service_id, service_name, container_id)
	SELECT s.org_id, 'app', s.project_id, s.id, s.name, s.container_id
	FROM (SELECT COALESCE(pc.org_id, d.org_id) AS org_id, a.project_id, a.id, a.name, COALESCE(a.container_id, pc.id) AS container_id
		FROM apps a
			LEFT JOIN projects pc ON pc.id = COALESCE(a.container_id, a.project_id)
			LEFT JOIN database_instances d ON d.project_id = a.project_id
		WHERE a.status = $1 AND a.doc->>'stoppedBy' = $2) s
	WHERE s.org_id IS NOT NULL AND s.container_id IS NOT NULL
	  AND NOT EXISTS (SELECT 1 FROM credit_paused_services p WHERE p.kind = 'app' AND p.project_id = s.project_id AND p.service_id = s.id)
	ON CONFLICT (org_id, kind, project_id, service_id) DO NOTHING`

// RecordStopped writes the row of every app that credit stopped and that has none: another server took the row for
// stale just before the stop landed, and the server that stopped the app was lost before it wrote it again.
func (z *CreditZeroStore) RecordStopped(ctx context.Context) error {
	_, err := z.db.ExecContext(ctx, recordStoppedSQL, apphost.StatusStopped, string(apphost.StopByCredit))
	return err
}
