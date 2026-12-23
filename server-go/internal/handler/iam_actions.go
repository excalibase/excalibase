package handler

import (
	"net/http"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// ListActions answers with the actions a policy may name, sorted: the code's catalogue without the platform's own,
// which no policy can grant. Read by whoever may list policies.
func (h *IAMHandler) ListActions(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := h.caller(w, r, authz.IAMListPolicies); !ok {
		return
	}
	actions := []string{}
	for _, action := range authz.All() {
		if action.Service() != authz.ServicePlatform {
			actions = append(actions, string(action))
		}
	}
	slices.Sort(actions)
	writeJSON(w, map[string]any{"actions": actions})
}
