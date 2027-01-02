package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

// RoomRefusal is a refusal for lack of the platform's room that names what was asked for (EXC-1376). It
// is still the refusal that caused it, so a caller answers it with the same status.
type RoomRefusal struct {
	asked string
	cause error
	// instead is what the customer can do on their own; empty for most.
	instead string
}

func (r *RoomRefusal) Error() string { return domain.NoRoom(r.asked) + r.instead }
func (r *RoomRefusal) Unwrap() error { return r.cause }

// Detail keeps for the log what the cause holds back from the customer.
func (r *RoomRefusal) Detail() string {
	var detailed interface{ Detail() string }
	if errors.As(r.cause, &detailed) {
		return detailed.Detail()
	}
	return r.cause.Error()
}

// NoRoomFor gives a refusal for lack of room the name of what was asked for; any other error is left alone.
func NoRoomFor(asked string, err error) error {
	if !isRoomRefusal(err) {
		return err
	}
	return &RoomRefusal{asked: asked, cause: err}
}

// isRoomRefusal says the platform had no room. A room that could not be read is not one.
func isRoomRefusal(err error) bool {
	for _, refusal := range []error{ErrNotEnoughCapacity, ErrNoPodSlots, ErrPlanDoesNotFit, ErrDiskRoomShort,
		storagebudget.ErrExceeded, k8s.ErrNoVolumeRoom} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	var nodes *NotEnoughNodesError
	return errors.As(err, &nodes)
}

// roomAsk is what a room check was for: the words the customer reads, and the size staff's alert is kept
// by, so that room found for a smaller one closes nothing.
type roomAsk struct{ words, size string }

func (a roomAsk) report() string { return a.words + " (" + a.size + ")" }

func sizedAsk(words string, engine domain.DatabaseType, documentDB bool, shape config.TierConfig, disk string) roomAsk {
	kind := "Postgres"
	switch {
	case engine == domain.MySQL:
		kind = "MySQL"
	case documentDB:
		kind = "DocumentDB"
	}
	return roomAsk{words: words, size: fmt.Sprintf("%s, CPU %s, memory %s, disk %s", kind, shape.CPU, shape.Memory, disk)}
}

func databaseAsk(tierType domain.TierType, engine domain.DatabaseType, documentDB bool, tier config.TierConfig) roomAsk {
	return sizedAsk(askedDatabase(tierType, tier.Instances), engine, documentDB, tier, tier.StorageSize)
}

func copiesAsk(tierType domain.TierType, inst *domain.DatabaseInstance, shape config.TierConfig, disk string) roomAsk {
	return sizedAsk(askedCopies(tierType, shape.Instances), inst.DBType, inst.DocumentDB, shape, disk)
}

// reportBuildWithoutRoom tells staff when a build lost the room between the check and the write. It names
// the size as the check did; a plan that cannot be read leaves an alert of its own, which stays open.
func (s *ProvisioningService) reportBuildWithoutRoom(ctx context.Context, inst *domain.DatabaseInstance, err error) {
	if !isRoomRefusal(err) {
		return
	}
	tier, readErr := s.tierConfig(context.WithoutCancel(ctx), inst.Tier)
	if readErr == nil && inst.DBType == domain.MySQL {
		tier, readErr = config.MySQLPlan(tier)
	}
	if readErr != nil {
		log.Printf("WARN: size of the refused database %s: %v", inst.ProjectID, readErr)
	}
	tier.Instances, tier.StorageSize = 0, inst.StorageSize
	if inst.Copies != nil {
		tier.Instances = *inst.Copies
	}
	s.reportRoom(databaseAsk(inst.Tier, inst.DBType, inst.DocumentDB, tier), true)
}

func planName(tier domain.TierType) string { return strings.ToLower(string(tier)) + " plan" }

func askedDatabase(tier domain.TierType, copies int) string {
	if copies > 1 {
		return fmt.Sprintf("a new database with %d copies on the %s", copies, planName(tier))
	}
	return "a new database on the " + planName(tier)
}

func askedCopies(tier domain.TierType, copies int) string {
	return fmt.Sprintf("%d copies of a database on the %s", copies, planName(tier))
}

// OnNoRoom is told the words and size of what is refused for room (refused) and of what is admitted.
func (s *ProvisioningService) OnNoRoom(report func(asked string, refused bool)) { s.onNoRoom = report }

func (s *ProvisioningService) reportRoom(ask roomAsk, refused bool) {
	if s.onNoRoom != nil {
		s.onNoRoom(ask.report(), refused)
	}
}

// answerRefusedRoom reports a refusal for room and words it with what was asked for.
func (s *ProvisioningService) answerRefusedRoom(ask roomAsk, err error) error {
	if isRoomRefusal(err) {
		s.reportRoom(ask, true)
	}
	return NoRoomFor(ask.words, err)
}

// answerRoom is answerRefusedRoom for a whole room check, so an admitted one is reported too.
func (s *ProvisioningService) answerRoom(ask roomAsk, err error) error {
	if err == nil {
		s.reportRoom(ask, false)
		return nil
	}
	return s.answerRefusedRoom(ask, err)
}

// askDatabaseRoom asks the servers, the storage and then CPU and memory for a new database's room.
func (s *ProvisioningService) askDatabaseRoom(ctx context.Context, req *domain.ProvisioningRequest, tierType domain.TierType,
	tier config.TierConfig) error {
	if err := s.RequireNodeSpread(ctx, tierType, tier); err != nil {
		return err
	}
	if err := s.requireStorageRoom(ctx, req.StorageClass, tier); err != nil {
		return err
	}
	if s.k8sClient == nil {
		return nil
	}
	return s.checkClusterCapacity(tier, req.DocumentDB)
}
