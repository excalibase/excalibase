package postgres

import (
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ReplicaSlotHolders lists the replicas CreateReplicaWithinLimit counts: every replica of the source except a
// FAILED one that never became ready. The rule is the one orgSlotHoldersSQL gives a project (EXC-1096): a
// FAILED row with a major upgrade run on file was live, so it keeps its slot.
func (s *Store) ReplicaSlotHolders(sourceProjectID string) ([]*domain.DatabaseInstance, error) {
	replicas, err := s.FindReplicasOf(sourceProjectID)
	if err != nil {
		return nil, err
	}
	held := replicas[:0:0]
	for _, replica := range replicas {
		if replica.Status != string(domain.StageFailed) {
			held = append(held, replica)
			continue
		}
		var live bool
		if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM database_major_upgrades WHERE project_id = $1)`, replica.ProjectID).Scan(&live); err != nil {
			return nil, fmt.Errorf("read whether replica %s was live: %w", replica.ProjectID, err)
		}
		if live {
			held = append(held, replica)
		}
	}
	return held, nil
}

var _ storage.ReplicaSlotReader = (*Store)(nil)

// countReplicaSlots counts the replicas of a source that hold one of its slots: every replica except a FAILED
// one that never became ready. A FAILED replica with a major upgrade run on file was live and keeps its slot
// (the rule orgSlotHoldersSQL gives a project, EXC-1096).
func countReplicaSlots(q execQuerier, sourceProjectID string) (int, error) {
	var held int
	if err := q.QueryRow(`SELECT COUNT(*) FROM database_instances r WHERE r.kind = 'READ_REPLICA' AND r.source_project_id = $1
		AND (r.status <> $2 OR EXISTS (SELECT 1 FROM database_major_upgrades u WHERE u.project_id = r.project_id))`,
		sourceProjectID, string(domain.StageFailed)).Scan(&held); err != nil {
		return 0, fmt.Errorf("count the source's replicas: %w", err)
	}
	return held, nil
}
