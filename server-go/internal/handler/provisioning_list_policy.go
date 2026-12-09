package handler

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

// errPoliciesUnreadable is the answer to a list the policies filter when their grants cannot be read.
const errPoliciesUnreadable = "could not read the access policies; try again"

// DatabaseContainers says which project container holds each database, for every database at once.
type DatabaseContainers interface {
	DatabaseContainers(ctx context.Context) (map[string]string, error)
}

// SetDatabaseContainers wires the read a list needs to decide each database by the container that holds it.
func (h *ProvisioningHandler) SetDatabaseContainers(c DatabaseContainers) { h.containers = c }

// policyVisible is whether the policies let the caller see a database in the list, decided from grants and the
// database-to-container map read once for the request. Without policies in play every database is visible; a
// read that fails is an error, never a shorter list.
func (h *ProvisioningHandler) policyVisible(ctx context.Context, userID string, orgIDs map[string]bool) (func(*domain.DatabaseInstance) bool, error) {
	list, err := policyctx.ListPolicy(ctx, userID, slices.Sorted(maps.Keys(orgIDs)))
	if err != nil {
		return nil, err
	}
	if list == nil {
		return func(*domain.DatabaseInstance) bool { return true }, nil
	}
	if h.containers == nil {
		return nil, policyctx.ErrUnreadable
	}
	containers, err := h.containers.DatabaseContainers(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the containers of the databases: %w", err)
	}
	return func(inst *domain.DatabaseInstance) bool {
		containerID := containers[inst.ProjectID]
		return containerID != "" && policyctx.ListAllows(list, inst.OrgID, containerID, "", authz.ProjectGet)
	}, nil
}

// orgIDsInOrder is the ids of the orgs, in the order given.
func orgIDsInOrder(orgs []*domain.Org) []string {
	ids := make([]string, 0, len(orgs))
	for _, org := range orgs {
		ids = append(ids, org.ID)
	}
	return ids
}

// visibleInstances is the databases of the caller's orgs the policies let them see.
func (h *ProvisioningHandler) visibleInstances(ctx context.Context, userID string, orgIDs map[string]bool, all []*domain.DatabaseInstance) ([]*domain.DatabaseInstance, error) {
	visible, err := h.policyVisible(ctx, userID, orgIDs)
	if err != nil {
		return nil, err
	}
	var kept []*domain.DatabaseInstance
	for _, inst := range all {
		if orgIDs[inst.OrgID] && visible(inst) {
			kept = append(kept, inst)
		}
	}
	return kept, nil
}
