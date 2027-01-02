//go:build integration

package apphost_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// pausingCuts is the listed apps of this test's projects, in the order of the list.
func pausingCuts(t *testing.T, store *apphost.PostgresAppStore) (ours []string) {
	t.Helper()
	apps, err := store.ListPausing()
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range apps {
		if strings.HasPrefix(app.ProjectID, "proj_cut_") {
			ours = append(ours, app.ID)
		}
	}
	return ours
}

func TestPGAppStore_ListPausingNamesOnlyStopsNotEndedOldestFirst(t *testing.T) {
	ensureProjects(t, "proj_cut_a", "proj_cut_b")
	store := newPGAppStore(t)
	for id, project := range map[string]string{"app_cut_1": "proj_cut_a", "app_cut_2": "proj_cut_b", "app_cut_3": "proj_cut_b"} {
		if err := store.Create(sampleApp(project, id, "web-"+id[len(id)-1:]), 5); err != nil {
			t.Fatal(err)
		}
	}
	if got := pausingCuts(t, store); got != nil {
		t.Errorf("no stop has begun, and %v are listed", got)
	}
	from := []string{apphost.StatusCreated, apphost.StatusRunning, apphost.StatusStopped}
	for _, app := range [][2]string{{"proj_cut_b", "app_cut_2"}, {"proj_cut_a", "app_cut_1"}} {
		if _, err := store.Transition(app[0], app[1], from, apphost.StatusPausing); err != nil {
			t.Fatal(err)
		}
	}
	if got := pausingCuts(t, store); !slices.Equal(got, []string{"app_cut_2", "app_cut_1"}) {
		t.Errorf("listed %v, want the older one first", got)
	}
	if _, err := store.Transition("proj_cut_b", "app_cut_2", []string{apphost.StatusPausing}, apphost.StatusStopped); err != nil {
		t.Fatal(err)
	}
	if got := pausingCuts(t, store); !slices.Equal(got, []string{"app_cut_1"}) {
		t.Errorf("listed %v after the first one ended", got)
	}
}
