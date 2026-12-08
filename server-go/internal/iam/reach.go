package iam

import (
	"sync"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// ownerOnlyActions are the catalogued actions only the top rung holds.
var ownerOnlyActions = sync.OnceValue(func() []authz.Action {
	var only []authz.Action
	for _, action := range authz.All() {
		if lowest, known := routepolicy.RoleFor(action); known && lowest == domain.OrgRoleOwner {
			only = append(only, action)
		}
	}
	return only
})

// ReachesOwner reports whether an allow statement names an action only an Owner holds, on any
// resource: the policy hands over owner-level power wherever it is attached.
func (p *Policy) ReachesOwner() bool {
	for _, one := range p.statements {
		if one.effect != Allow {
			continue
		}
		for _, action := range ownerOnlyActions() {
			if one.actions.matches(action) {
				return true
			}
		}
	}
	return false
}
