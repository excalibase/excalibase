package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// fakeNodes is a platform with a fixed number of usable nodes.
type fakeNodes struct {
	nodes int
	err   error
	// copiesErr is what RequireOrgCopiesWithin answers (EXC-952).
	copiesErr error
	asked     []string
}

func (f *fakeNodes) RequireOrgCopiesWithin(context.Context, string, domain.TierType) error {
	return f.copiesErr
}

func (f *fakeNodes) RequireNodeCount(_ context.Context, tier domain.TierType, instances int) error {
	f.asked = append(f.asked, fmt.Sprintf("%s:%d", tier, instances))
	if f.err != nil {
		return f.err
	}
	if instances > 1 && instances > f.nodes {
		return &service.NotEnoughNodesError{Tier: tier, Instances: instances, Nodes: f.nodes}
	}
	return nil
}

func (f *fakeNodes) RequireNodesForTier(ctx context.Context, tier domain.TierType) error {
	tc, _ := config.GetTierConfig(tier)
	return f.RequireNodeCount(ctx, tier, tc.Instances)
}

func TestProjectCreationRefusalsForNodePlacement(t *testing.T) {
	cases := map[string]struct {
		err  error
		code int
	}{
		"too few nodes":    {&service.NotEnoughNodesError{Tier: domain.Standard, Instances: 3, Nodes: 1}, http.StatusConflict},
		"nodes unreadable": {fmt.Errorf("%w: down", service.ErrNodePlacementUnknown), http.StatusServiceUnavailable},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			if !writeProjectCreationError(w, c.err) || w.Code != c.code {
				t.Fatalf("got %d, want %d", w.Code, c.code)
			}
			if strings.Contains(w.Body.String(), "down") {
				t.Errorf("the lookup's own error must stay in the log: %s", w.Body.String())
			}
		})
	}
}

func patchOrgTierWith(t *testing.T, nodes *fakeNodes, tier string) *httptest.ResponseRecorder {
	t.Helper()
	w, _ := consoleTier(t, nodes, consoleAdmin, "org-plan", `{"tier":"`+tier+`","reason":"plan agreed with the customer"}`)
	return w
}

func TestUpdateOrgTier_RefusedWhenThePlatformCannotSpreadThePlan(t *testing.T) {
	w := patchOrgTierWith(t, &fakeNodes{nodes: 1}, "STANDARD")
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "We can't create this right now") || strings.Contains(w.Body.String(), "machine") {
		t.Fatalf("got %d %s, want 409 with the one capacity sentence and no machine count", w.Code, w.Body.String())
	}
	if w := patchOrgTierWith(t, &fakeNodes{nodes: 3}, "STANDARD"); w.Code != http.StatusOK {
		t.Fatalf("3 nodes take the standard plan: got %d %s", w.Code, w.Body.String())
	}
}

func TestUpdateOrgTier_RefusedWithoutANodeCheck(t *testing.T) {
	if w := patchOrgTierWith(t, nil, "STANDARD"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("an unchecked plan change must be refused: got %d %s", w.Code, w.Body.String())
	}
}

func TestTierHandler_Update_RefusesMoreInstancesThanNodes(t *testing.T) {
	store := &fakeTierStore{m: map[domain.TierType]config.TierConfig{}}
	h := NewTierHandler(store)
	nodes := &fakeNodes{nodes: 3}
	h.SetNodePlacement(nodes)
	body := `{"instances":5,"cpu":"2","memory":"4Gi","storageSize":"50Gi","maxStorageSize":"500Gi","maxAppDiskSize":"20Gi","maxApps":5}`

	rec := httptest.NewRecorder()
	h.Update(rec, newTierReqWithParam("PUT", body, "STANDARD"))
	if rec.Code != http.StatusConflict {
		t.Fatalf("got %d %s, want 409", rec.Code, rec.Body.String())
	}
	if _, stored := store.m[domain.Standard]; stored {
		t.Error("a refused spec must not be stored")
	}
}

// planEditNodes is a platform whose plan-edit check asks nothing, as with per-database copies on.
type planEditNodes struct {
	fakeNodes
	edited []string
}

func (p *planEditNodes) RequireNodesForPlanEdit(_ context.Context, tier domain.TierType, instances int) error {
	p.edited = append(p.edited, fmt.Sprintf("%s:%d", tier, instances))
	return nil
}

func TestTierHandler_Update_UsesThePlanEditCheckWhenThePlatformHasOne(t *testing.T) {
	store := &fakeTierStore{m: map[domain.TierType]config.TierConfig{}}
	h := NewTierHandler(store)
	nodes := &planEditNodes{fakeNodes: fakeNodes{nodes: 1}}
	h.SetNodePlacement(nodes)
	body := `{"instances":3,"cpu":"2","memory":"4Gi","storageSize":"50Gi","maxStorageSize":"500Gi","maxAppDiskSize":"20Gi","maxApps":5}`

	rec := httptest.NewRecorder()
	h.Update(rec, newTierReqWithParam("PUT", body, "STANDARD"))
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d %s, want 200: the plan-edit check asks nothing of one node", rec.Code, rec.Body.String())
	}
	if len(nodes.edited) != 1 || len(nodes.asked) != 0 {
		t.Errorf("plan-edit asked %v, node count asked %v; want only the plan-edit check", nodes.edited, nodes.asked)
	}
}
