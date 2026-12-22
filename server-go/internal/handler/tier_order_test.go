package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1063: a lower plan never offers more apps or projects than a higher one.

func builtinTierStore(t *testing.T) *fakeTierStore {
	t.Helper()
	m := map[domain.TierType]config.TierConfig{}
	for _, tier := range []domain.TierType{domain.Free, domain.Standard, domain.Enterprise} {
		tc, err := config.GetTierConfig(tier)
		if err != nil {
			t.Fatal(err)
		}
		// One instance, so an edit needs no node placement check.
		tc.Instances = 1
		m[tier] = tc
	}
	return &fakeTierStore{m: m}
}

// putTierCounts saves a tier's row back with its two counts changed.
func putTierCounts(t *testing.T, store *fakeTierStore, tier domain.TierType, maxApps, maxProjects int) *httptest.ResponseRecorder {
	t.Helper()
	dto := toTierDTO(tier, store.m[tier])
	dto.MaxApps, dto.MaxProjects = &maxApps, maxProjects
	body, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	NewTierHandler(store).Update(rec, newTierReqWithParam("PUT", string(body), string(tier)))
	return rec
}

func TestTierEditKeepsThePlansInOrder(t *testing.T) {
	// Built-in rows: apps 2, 5, 20; projects 1, 5, unlimited (0).
	cases := []struct {
		name              string
		tier              domain.TierType
		apps, projects    int
		refusedFieldNamed string
	}{
		{"free apps above standard", domain.Free, 6, 1, "maxApps"},
		{"free apps equal to standard", domain.Free, 5, 1, ""},
		{"free projects above standard", domain.Free, 2, 6, "maxProjects"},
		{"free projects equal to standard", domain.Free, 2, 5, ""},
		{"free unlimited projects", domain.Free, 2, 0, "maxProjects"},
		{"standard apps below free", domain.Standard, 1, 5, "maxApps"},
		{"standard apps above enterprise", domain.Standard, 21, 5, "maxApps"},
		{"standard unlimited projects like enterprise", domain.Standard, 5, 0, ""},
		{"enterprise apps below standard", domain.Enterprise, 4, 0, "maxApps"},
		{"enterprise limited projects below standard", domain.Enterprise, 20, 4, "maxProjects"},
		{"enterprise limited projects above standard", domain.Enterprise, 20, 50, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assertTierEdit(t, tc.tier, tc.apps, tc.projects, tc.refusedFieldNamed) })
	}
}

// assertTierEdit saves a built-in row with these counts: stored when refusedField is empty, else
// refused naming that field with nothing stored.
func assertTierEdit(t *testing.T, tier domain.TierType, apps, projects int, refusedField string) {
	t.Helper()
	store := builtinTierStore(t)
	before := store.m[tier]
	rec := putTierCounts(t, store, tier, apps, projects)
	stored := store.m[tier]
	if refusedField == "" {
		if rec.Code != http.StatusOK || stored.MaxApps != apps || stored.MaxProjects != projects {
			t.Fatalf("got %d %s, want the edit stored", rec.Code, rec.Body.String())
		}
		return
	}
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), refusedField) {
		t.Fatalf("got %d %s, want 400 naming %s", rec.Code, rec.Body.String(), refusedField)
	}
	if stored.MaxApps != before.MaxApps || stored.MaxProjects != before.MaxProjects {
		t.Fatal("a refused edit was stored")
	}
}

// Rows already out of order (an install edited before the rule) stay editable: only a count this edit
// changes is judged, so another field can be saved and the count brought back.
func TestTierEditOfAnOutOfOrderRowStillSaves(t *testing.T) {
	store := builtinTierStore(t)
	free := store.m[domain.Free]
	free.MaxApps = 6
	store.m[domain.Free] = free

	if rec := putTierCounts(t, store, domain.Free, 6, 1); rec.Code != http.StatusOK {
		t.Fatalf("counts left as they are: got %d %s", rec.Code, rec.Body.String())
	}
	if rec := putTierCounts(t, store, domain.Free, 2, 1); rec.Code != http.StatusOK {
		t.Fatalf("bringing the count back: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestTierEditIsNotStoredWhenTheOtherPlansCannotBeRead(t *testing.T) {
	store := builtinTierStore(t)
	broken := &unreadablePlanStore{fakeTierStore: store, unreadable: domain.Standard}
	dto := toTierDTO(domain.Free, store.m[domain.Free])
	apps := 3
	dto.MaxApps = &apps
	body, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	NewTierHandler(broken).Update(rec, newTierReqWithParam("PUT", string(body), string(domain.Free)))
	if rec.Code != http.StatusInternalServerError || store.m[domain.Free].MaxApps != 2 {
		t.Fatalf("got %d %s with FREE at %d, want 500 and nothing stored", rec.Code, rec.Body.String(), store.m[domain.Free].MaxApps)
	}
	if strings.Contains(rec.Body.String(), "connection reset") {
		t.Fatalf("the store's error reached the caller: %s", rec.Body.String())
	}
}

// unreadablePlanStore fails the read of one plan.
type unreadablePlanStore struct {
	*fakeTierStore
	unreadable domain.TierType
}

func (s *unreadablePlanStore) GetTierConfig(ctx context.Context, tier domain.TierType) (config.TierConfig, bool, error) {
	if tier == s.unreadable {
		return config.TierConfig{}, false, errors.New("connection reset")
	}
	return s.fakeTierStore.GetTierConfig(ctx, tier)
}
