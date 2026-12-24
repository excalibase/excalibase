package handler

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// NodePlacement refuses a plan whose database instances cannot each get their
// own node. *service.ProvisioningService implements it.
type NodePlacement interface {
	RequireNodesForTier(ctx context.Context, tier domain.TierType) error
	RequireNodeCount(ctx context.Context, tier domain.TierType, instances int) error
}

// planEditGuard is the node check for saving a plan's instance count, which asks nothing while copies are
// each database's own choice. *service.ProvisioningService implements it.
type planEditGuard interface {
	RequireNodesForPlanEdit(ctx context.Context, tier domain.TierType, instances int) error
}

var (
	_ planEditGuard = (*service.ProvisioningService)(nil)
	_ copiesGuard   = (*service.ProvisioningService)(nil)
)

// errNodePlacementUnchecked refuses a plan change nothing could check.
const errNodePlacementUnchecked = "the platform's nodes could not be checked for this plan"

// writeNodePlacementError answers a node refusal and reports whether it wrote
// the response: too few nodes is the caller's conflict (409), an unreadable
// cluster is ours (503, details logged only).
func writeNodePlacementError(w http.ResponseWriter, err error) bool {
	var tooFew *service.NotEnoughNodesError
	switch {
	case errors.As(err, &tooFew):
		httpError(w, roomText(err, tooFew), http.StatusConflict)
	case errors.Is(err, service.ErrNodePlacementUnknown):
		log.Printf("node placement refused: %v", err)
		httpError(w, service.ErrNodePlacementUnknown.Error(), http.StatusServiceUnavailable)
	default:
		return false
	}
	return true
}

// copiesGuard refuses a plan that allows fewer copies than one of the org's
// databases runs. *service.ProvisioningService implements it; a placement
// that does not asks nothing about copies.
type copiesGuard interface {
	RequireOrgCopiesWithin(ctx context.Context, orgID string, tier domain.TierType) error
}
