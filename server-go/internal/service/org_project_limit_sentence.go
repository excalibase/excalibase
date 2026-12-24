package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// maxNamedHolders is how many projects the refusal names; a plan can allow more than a sentence holds.
const maxNamedHolders = 10

// limitSentence is the one sentence every refusal for want of a project slot says: the plan's limit, which of
// the customer's own projects hold the slots and in what state, and what the customer can do about it. It has
// no organisation id, project id, host or internal status word. It has no full stop, so a caller can add to it.
func limitSentence(limit int, holders []storage.SlotHolder) string {
	head, be := "Your plan allows 1 project", "it is"
	if limit != 1 {
		head, be = fmt.Sprintf("Your plan allows %d projects", limit), "they are"
	}
	sentence := head + " and " + be + " in use"
	if len(holders) > 0 {
		sentence += " by " + holderList(holders)
	}
	return sentence + "; delete one to free a slot, or move to a larger plan"
}

// holderList names the holders, "a" (state) and "b" (state), cut after maxNamedHolders.
func holderList(holders []storage.SlotHolder) string {
	shown := holders
	if len(shown) > maxNamedHolders {
		shown = shown[:maxNamedHolders]
	}
	parts := make([]string, 0, len(shown)+1)
	for _, h := range shown {
		parts = append(parts, fmt.Sprintf("%s (%s)", holderName(h.Name), holderState(h.Status)))
	}
	if rest := len(holders) - len(shown); rest > 0 {
		parts = append(parts, fmt.Sprintf("and %d more", rest))
	}
	if len(parts) == 1 {
		return parts[0]
	}
	if len(holders) > len(shown) {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func holderName(name string) string {
	if strings.TrimSpace(name) == "" {
		return "an unnamed project"
	}
	return fmt.Sprintf("%q", name)
}

// The words a project that holds a slot is described with.
const (
	stateRunning    = "running"
	statePaused     = "paused"
	statePausing    = "pausing"
	stateStarting   = "starting"
	stateCreating   = "being created"
	stateRestoring  = "being restored"
	stateNoDatabase = "no database"
	stateFailedUsed = "failed, but still in use"
)

// holderState says in the customer's words what state a project that holds a slot is in.
func holderState(status string) string {
	switch status {
	case "":
		return stateNoDatabase
	case string(domain.StatusActive):
		return stateRunning
	case string(domain.StatusPaused):
		return statePaused
	case string(domain.StatusPausing):
		return statePausing
	case string(domain.StatusResuming):
		return stateStarting
	case domain.StatusProvisioning:
		return stateCreating
	case string(domain.StatusRestoring):
		return stateRestoring
	case string(domain.StageFailed):
		return stateFailedUsed
	}
	return strings.ToLower(strings.ReplaceAll(status, "_", " "))
}

// slotHolders reads the projects holding the organisation's slots, to name them.
func (s *ProvisioningService) slotHolders(orgID string) []storage.SlotHolder {
	return orgSlotHolders(s.store, orgID)
}

// orgSlotHolders reads them from a store. The names only explain a refusal that stands anyway, so a store
// that cannot list them (or fails, which is logged) leaves the sentence without names.
func orgSlotHolders(store storage.InstanceStore, orgID string) []storage.SlotHolder {
	lister, ok := store.(storage.OrgSlotHolderStore)
	if !ok {
		return nil
	}
	holders, err := lister.OrgSlotHolders(orgID)
	if err != nil {
		log.Printf("ERROR: list the projects holding the slots of org %s: %v", orgID, err)
		return nil
	}
	return holders
}

// limitError is the refusal for an organisation with no free slot, naming the projects that hold them.
func (s *ProvisioningService) limitError(orgID string, limit int, tier domain.TierType) *OrgProjectLimitError {
	return &OrgProjectLimitError{Limit: limit, Tier: tier, Holders: s.slotHolders(orgID)}
}

// slotRefusal turns the store's "no free slot" into the refusal naming the holders; any other error is
// returned as it came.
func (s *ProvisioningService) slotRefusal(err error, orgID string, limit int, tier domain.TierType) error {
	if errors.Is(err, storage.ErrOrgProjectLimitReached) {
		return s.limitError(orgID, limit, tier)
	}
	return err
}

// restoreLimitError is limitError for getting a deleted project back.
func (s *ProvisioningService) restoreLimitError(orgID string, limit int, due *time.Time) *RestoreProjectLimitError {
	return &RestoreProjectLimitError{Limit: limit, Holders: s.slotHolders(orgID), DueAt: due}
}

// ProjectLimitSentence is the refusal's sentence for a path that builds no error of its own (the empty
// project create): the same words, for the organisation's own holders.
func (s *ProvisioningService) ProjectLimitSentence(_ context.Context, orgID string, limit int) string {
	return limitSentence(limit, s.slotHolders(orgID))
}
