package service

import (
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ReplicaHolder is one of a source's replicas, as a refusal for want of a replica slot names it.
type ReplicaHolder struct {
	Name   string
	Status string
	// DueAt is when a replica waiting for its deletion goes; empty for any other.
	DueAt string
}

// ReplicaLimitError is the refusal for a source whose plan has no free replica slot. It names the customer's
// own replicas that hold the slots, including one waiting for its deletion, which keeps its slot until its
// grace ends because cancelling the deletion brings it back. It never shows an id or an internal status word.
type ReplicaLimitError struct {
	Limit   int
	Holders []ReplicaHolder
}

func (e *ReplicaLimitError) Error() string {
	if e.Limit <= 0 {
		return "Your plan does not include read replicas; move to a larger plan to add one"
	}
	head := "Your plan allows 1 read replica for this database and it is"
	if e.Limit != 1 {
		head = fmt.Sprintf("Your plan allows %d read replicas for this database and they are", e.Limit)
	}
	sentence := head + " in use"
	if len(e.Holders) > 0 {
		sentence += ": " + replicaHolderList(e.Holders)
	}
	return sentence + "; delete one to free a slot, or move to a larger plan"
}

// Unwrap identifies the refusal as the replica limit.
func (e *ReplicaLimitError) Unwrap() error { return storage.ErrReplicaLimitReached }

func replicaHolderList(holders []ReplicaHolder) string {
	shown := holders
	if len(shown) > maxNamedHolders {
		shown = shown[:maxNamedHolders]
	}
	parts := make([]string, 0, len(shown)+1)
	for _, h := range shown {
		if h.DueAt != "" {
			parts = append(parts, fmt.Sprintf("%s is waiting for deletion and holds a slot until %s", holderName(h.Name), h.DueAt))
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", holderName(h.Name), holderState(h.Status)))
	}
	if rest := len(holders) - len(shown); rest > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", rest))
	}
	return strings.Join(parts, "; ")
}

// replicaHolders reads the source's replicas to name them. The names only explain a refusal that stands
// anyway, so a store that cannot list them leaves the sentence without names.
func (s *ProvisioningService) replicaHolders(sourceID string) []ReplicaHolder {
	replicas, err := s.slotReplicas(sourceID)
	if err != nil {
		log.Printf("ERROR: list the replicas of %s to name them: %v", sourceID, err)
		return nil
	}
	holders := make([]ReplicaHolder, 0, len(replicas))
	for _, replica := range replicas {
		holder := ReplicaHolder{Name: replica.ProjectName, Status: replica.Status}
		if replica.Status == string(domain.StatusPendingDeletion) {
			holder.DueAt = "an unknown date"
			if replica.DeletionDueAt != nil {
				holder.DueAt = replica.DeletionDueAt.UTC().Format("2006-01-02")
			}
		}
		holders = append(holders, holder)
	}
	return holders
}

// slotReplicas are the replicas that hold the source's slots: the store's own answer when it gives one, and
// otherwise every replica that did not fail (a failed one never became ready and holds no slot, EXC-1096).
func (s *ProvisioningService) slotReplicas(sourceID string) ([]*domain.DatabaseInstance, error) {
	if reader, ok := s.store.(storage.ReplicaSlotReader); ok {
		return reader.ReplicaSlotHolders(sourceID)
	}
	replicas, err := s.replicasOf(sourceID)
	if err != nil {
		return nil, err
	}
	held := replicas[:0:0]
	for _, replica := range replicas {
		if storage.HoldsReplicaSlot(replica) {
			held = append(held, replica)
		}
	}
	return held, nil
}
