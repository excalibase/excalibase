package apphost

import (
	"errors"
	"slices"
	"testing"
)

func secretVar(project, app, name string) EnvVar {
	ref := AppSecretRef(project, app, name)
	return EnvVar{Name: name, Kind: KindSecret, Secret: &ref}
}

func TestStaleSecretPaths(t *testing.T) {
	const p, a = "proj1", "app1"
	literal := EnvVar{Name: "S1", Kind: KindLiteral, Value: strPtr("x")}
	foreign := EnvVar{Name: "F", Kind: KindSecret, Secret: &SecretRef{Path: "projects/other/apps/z/env/F", Key: "value"}}
	cases := []struct {
		name     string
		old, now []EnvVar
		want     []string
	}{
		{"removed", []EnvVar{secretVar(p, a, "S1"), secretVar(p, a, "S2")}, []EnvVar{secretVar(p, a, "S2")}, []string{AppSecretRef(p, a, "S1").Path}},
		{"secret turned literal", []EnvVar{secretVar(p, a, "S1")}, []EnvVar{literal}, []string{AppSecretRef(p, a, "S1").Path}},
		{"renamed", []EnvVar{secretVar(p, a, "S1")}, []EnvVar{secretVar(p, a, "S2")}, []string{AppSecretRef(p, a, "S1").Path}},
		{"unchanged", []EnvVar{secretVar(p, a, "S1")}, []EnvVar{secretVar(p, a, "S1")}, nil},
		{"no secrets", []EnvVar{literal}, nil, nil},
		{"a path outside the app's own prefix is never touched", []EnvVar{foreign}, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := StaleSecretPaths(p, a, c.old, c.now)
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %v want %v", got, c.want)
			}
		})
	}
}

type reaperStore struct {
	Store
	stored    *App
	updateErr error
	updates   int
}

func (s *reaperStore) Get(string, string) (*App, error) { c := *s.stored; return &c, nil }
func (s *reaperStore) Update(app *App, _ int) error {
	s.updates++
	if s.updateErr != nil {
		return s.updateErr
	}
	return nil
}

type reaperVault struct {
	paths     map[string]bool
	deleteErr error
}

func (v *reaperVault) Delete(path string) error {
	if v.deleteErr != nil {
		return v.deleteErr
	}
	delete(v.paths, path)
	return nil
}

func reaperFixture() (*reaperStore, *reaperVault, *App) {
	old := &App{ID: "app1", ProjectID: "proj1", Version: 3, Env: []EnvVar{secretVar("proj1", "app1", "S1"), secretVar("proj1", "app1", "S2")}}
	v := &reaperVault{paths: map[string]bool{AppSecretRef("proj1", "app1", "S1").Path: true, AppSecretRef("proj1", "app1", "S2").Path: true}}
	next := &App{ID: "app1", ProjectID: "proj1", Version: 3, Env: []EnvVar{secretVar("proj1", "app1", "S2")}}
	return &reaperStore{stored: old}, v, next
}

func TestReapingStoreDeletesTheRemovedSecretAndKeepsTheRest(t *testing.T) {
	st, v, next := reaperFixture()
	if err := ReapingSecrets(st, v).Update(next, 3); err != nil {
		t.Fatal(err)
	}
	if v.paths[AppSecretRef("proj1", "app1", "S1").Path] {
		t.Fatal("removed secret S1 is still in the vault")
	}
	if !v.paths[AppSecretRef("proj1", "app1", "S2").Path] {
		t.Fatal("kept secret S2 was deleted")
	}
}

func TestReapingStoreDeletesNothingWhenTheWriteFails(t *testing.T) {
	st, v, next := reaperFixture()
	st.updateErr = ErrAppVersionConflict
	if err := ReapingSecrets(st, v).Update(next, 3); !errors.Is(err, ErrAppVersionConflict) {
		t.Fatalf("want the conflict, got %v", err)
	}
	if len(v.paths) != 2 {
		t.Fatalf("a failed write must not delete: %v", v.paths)
	}
}

func TestReapingStoreDeletesNothingWhenTheRowMovedOnSinceTheRead(t *testing.T) {
	st, v, next := reaperFixture()
	st.stored.Version = 4 // another write landed between the caller's read and ours
	if err := ReapingSecrets(st, v).Update(next, 3); err != nil {
		t.Fatal(err)
	}
	if len(v.paths) != 2 {
		t.Fatalf("an old record that is not the one replaced must not drive a delete: %v", v.paths)
	}
}

func TestReapingStoreStillSucceedsWhenTheVaultDeleteFails(t *testing.T) {
	st, v, next := reaperFixture()
	v.deleteErr = errors.New("vault down")
	if err := ReapingSecrets(st, v).Update(next, 3); err != nil {
		t.Fatalf("the row is already correct, the request must not fail: %v", err)
	}
}

func TestReapingSecretsWithoutAVaultReturnsTheStoreUnchanged(t *testing.T) {
	st := &reaperStore{}
	if got := ReapingSecrets(st, nil); got != Store(st) {
		t.Fatal("no vault: the store must be returned as it is")
	}
}
