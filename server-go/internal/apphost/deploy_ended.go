package apphost

import (
	"database/sql"
	"fmt"
)

// EndedByPause: the app was paused, by its owner or by the platform, before the deploy was finished.
const EndedByPause = "pause"

const pausedBeforeItFinished = "the app was paused before this deploy was finished"

// EndedByAppPause is true for a deploy a pause of its app ended, until it serves after all.
func (d *Deploy) EndedByAppPause() bool {
	return d.Status == DeployStatusAborted && d.Spec.EndedBy == EndedByPause
}

// AbortedCanary is true for a canary that ended without having served everything. A deploy a pause ended is aborted too.
func (d *Deploy) AbortedCanary() bool {
	return d.Status == DeployStatusAborted && d.Spec.EndedBy == ""
}

// settleDeploys brings the deploys in line with the app's new status; serving names the one a start brought up, if any.
func settleDeploys(tx *sql.Tx, projectID, appID, appStatus, serving string) error {
	if err := endUnfinished(tx, projectID, appID, appStatus); err != nil {
		return err
	}
	return recordServing(tx, projectID, appID, serving)
}

// endUnfinished ends the app's deploys that are under way: with its new status they no longer speak for the app. Only a
// pause is named: no newer deploy replaced them.
func endUnfinished(tx *sql.Tx, projectID, id, appStatus string) error {
	var err error
	if appStatus == StatusPausing {
		_, err = tx.Exec(
			`UPDATE app_deploys SET status = $3, failure_reason = $6, finished_at = now(), spec = spec || jsonb_build_object('endedBy', $7::text)
			 WHERE project_id = $1 AND app_id = $2 AND status IN ($4, $5)`,
			projectID, id, DeployStatusAborted, DeployStatusPending, DeployStatusRolling, pausedBeforeItFinished, EndedByPause)
	} else {
		_, err = tx.Exec(
			`UPDATE app_deploys SET status = $3 WHERE project_id = $1 AND app_id = $2 AND status IN ($4, $5)`,
			projectID, id, DeployStatusSuperseded, DeployStatusPending, DeployStatusRolling)
	}
	if err != nil {
		return fmt.Errorf("end the unfinished deploys: %w", err)
	}
	return nil
}

// recordServing writes that the deploy serves, when the history says it ended otherwise: the copies of a deploy that a
// pause, a newer deploy or a failure ended may be the ones that come up at a start.
func recordServing(tx *sql.Tx, projectID, appID, deployID string) error {
	if deployID == "" {
		return nil
	}
	if _, err := tx.Exec(
		`UPDATE app_deploys SET status = $4, failure_reason = NULL, finished_at = now(), spec = spec - 'endedBy'
		 WHERE project_id = $1 AND app_id = $2 AND id = $3 AND status IN ($5, $6, $7)`,
		projectID, appID, deployID, DeployStatusSucceeded, DeployStatusAborted, DeployStatusSuperseded, DeployStatusFailed); err != nil {
		return fmt.Errorf("record the deploy that serves: %w", err)
	}
	return nil
}
