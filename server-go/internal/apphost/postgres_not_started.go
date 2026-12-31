package apphost

import (
	"encoding/json"
	"fmt"
	"time"
)

// SuspensionTelling is SuspensionNotStarted while the owners are still being told.
const SuspensionTelling = "not-started-telling"

// NotStartedRecorder notes on an app a release gave up that its owners know.
type NotStartedRecorder interface {
	// ClaimNotStarted says whether the caller has to tell the owners: not when they were told after toldSince, nor
	// when another began to tell them after tellingSince.
	ClaimNotStarted(projectID, id string, now, toldSince, tellingSince time.Time) (bool, error)
	// EndNotStarted ends the caller's claim: the owners know, or the note goes away.
	EndNotStarted(projectID, id string, told bool) error
}

var _ NotStartedRecorder = (*PostgresAppStore)(nil)

// ClaimNotStarted is one statement, so of two servers only one tells the owners.
func (s *PostgresAppStore) ClaimNotStarted(projectID, id string, now, toldSince, tellingSince time.Time) (bool, error) {
	blob, err := json.Marshal(&Suspension{Kind: SuspensionTelling, Reason: "it did not start after a suspension ended", At: now})
	if err != nil {
		return false, fmt.Errorf("marshal app suspension: %w", err)
	}
	res, err := s.db.Exec(`UPDATE apps SET doc = jsonb_set(doc, '{suspension}', $3::jsonb) WHERE project_id = $1 AND id = $2
		AND CASE doc->'suspension'->>'kind' WHEN $4 THEN (doc->'suspension'->>'at')::timestamptz <= $5
			WHEN $6 THEN (doc->'suspension'->>'at')::timestamptz <= $7 ELSE TRUE END`,
		projectID, id, string(blob), SuspensionNotStarted, toldSince, SuspensionTelling, tellingSince)
	if err != nil {
		return false, fmt.Errorf("claim the notice of an app not started: %w", err)
	}
	claimed, err := res.RowsAffected()
	return claimed == 1, err
}

// EndNotStarted changes nothing once a start or another stop has written over the claim.
func (s *PostgresAppStore) EndNotStarted(projectID, id string, told bool) error {
	_, err := s.db.Exec(`UPDATE apps SET doc = CASE WHEN $3 THEN jsonb_set(doc, '{suspension,kind}', to_jsonb($4::text)) ELSE doc - 'suspension' END
		WHERE project_id = $1 AND id = $2 AND doc->'suspension'->>'kind' = $5`, projectID, id, told, SuspensionNotStarted, SuspensionTelling)
	if err != nil {
		return fmt.Errorf("end the notice of an app not started: %w", err)
	}
	return nil
}
