package apphost

import (
	"errors"
	"slices"
	"testing"
	"time"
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
	stored := *app
	s.stored = &stored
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
	if err := ReapingSecrets(st, v, &keptDeploys{}).Update(next, 3); err != nil {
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
	if err := ReapingSecrets(st, v, &keptDeploys{}).Update(next, 3); !errors.Is(err, ErrAppVersionConflict) {
		t.Fatalf("want the conflict, got %v", err)
	}
	if len(v.paths) != 2 {
		t.Fatalf("a failed write must not delete: %v", v.paths)
	}
}

func TestReapingStoreDeletesNothingWhenTheRowMovedOnSinceTheRead(t *testing.T) {
	st, v, next := reaperFixture()
	st.stored.Version = 4 // another write landed between the caller's read and ours
	if err := ReapingSecrets(st, v, &keptDeploys{}).Update(next, 3); err != nil {
		t.Fatal(err)
	}
	if len(v.paths) != 2 {
		t.Fatalf("an old record that is not the one replaced must not drive a delete: %v", v.paths)
	}
}

func TestReapingStoreStillSucceedsWhenTheVaultDeleteFails(t *testing.T) {
	st, v, next := reaperFixture()
	v.deleteErr = errors.New("vault down")
	if err := ReapingSecrets(st, v, &keptDeploys{}).Update(next, 3); err != nil {
		t.Fatalf("the row is already correct, the request must not fail: %v", err)
	}
}

func TestReapingSecretsWithoutAVaultReturnsTheStoreUnchanged(t *testing.T) {
	st := &reaperStore{}
	if got := ReapingSecrets(st, nil, nil); got != Store(st) {
		t.Fatal("no vault: the store must be returned as it is")
	}
}

// keptDeploys is a deploy store holding a fixed list of deploys.
type keptDeploys struct {
	DeployStore
	all        []*Deploy
	unfinished []*Deploy
	canaries   []*Deploy
	listErr    error
}

func (k *keptDeploys) GetLastSucceeded(string, string) (*Deploy, error) {
	if k.listErr != nil {
		return nil, k.listErr
	}
	for _, d := range k.all {
		if d.Status == DeployStatusSucceeded {
			return d, nil
		}
	}
	return nil, nil
}
func (k *keptDeploys) ListByApp(string, string, int) ([]*Deploy, error) { return k.all, nil }
func (k *keptDeploys) ListUnfinished() ([]*Deploy, error)               { return k.unfinished, nil }
func (k *keptDeploys) ListCanaries() ([]*Deploy, error)                 { return k.canaries, nil }
func (k *keptDeploys) Get(_, _, id string) (*Deploy, error) {
	for _, d := range k.all {
		if d.ID == id {
			return d, nil
		}
	}
	return nil, nil
}

func deployWith(id, status string, vars ...EnvVar) *Deploy {
	return &Deploy{ID: id, ProjectID: "proj1", AppID: "app1", Status: status, Config: DeployConfig{Env: vars}}
}

func keptFixture(deploys *keptDeploys) (*SecretReaper, *reaperVault, string) {
	st, v, _ := reaperFixture()
	st.stored.Env = []EnvVar{secretVar("proj1", "app1", "S2")}
	r := NewSecretReaper(v, deploys, st)
	r.now = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	return r, v, AppSecretRef("proj1", "app1", "S1").Path
}

func TestReapKeepsWhatAKeptDeployStillNames(t *testing.T) {
	s1 := secretVar("proj1", "app1", "S1")
	cases := []struct {
		name    string
		deploys *keptDeploys
		kept    bool
	}{
		{"the serving deploy", &keptDeploys{all: []*Deploy{deployWith("d0", DeployStatusSucceeded, s1)}}, true},
		{"a deploy in flight", &keptDeploys{unfinished: []*Deploy{deployWith("d1", DeployStatusRolling, s1)}}, true},
		{"a running canary", &keptDeploys{canaries: []*Deploy{deployWith("d1", DeployStatusCanary, s1)}}, true},
		{"a failed deploy is never restored", &keptDeploys{all: []*Deploy{deployWith("d1", DeployStatusFailed, s1)}}, false},
		{"a deploy of another app", &keptDeploys{unfinished: []*Deploy{{ID: "x", ProjectID: "proj1", AppID: "other", Config: DeployConfig{Env: []EnvVar{s1}}}}}, false},
		{"no deploy at all", &keptDeploys{}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, v, path := keptFixture(c.deploys)
			r.Reap("proj1", "app1", []string{path})
			if got := v.paths[path]; got != c.kept {
				t.Fatalf("entry present = %v, want %v", got, c.kept)
			}
		})
	}
}

func TestReapKeepsTheStandbyDeployOnlyWhileItsWindowIsOpen(t *testing.T) {
	s1 := secretVar("proj1", "app1", "S1")
	standby := deployWith("d0", DeployStatusSucceeded, s1)
	for name, c := range map[string]struct {
		until time.Time
		kept  bool
	}{
		"window open":   {time.Date(2026, 12, 22, 12, 30, 0, 0, time.UTC), true},
		"window closed": {time.Date(2026, 12, 22, 11, 30, 0, 0, time.UTC), false},
	} {
		t.Run(name, func(t *testing.T) {
			until := c.until
			serving := deployWith("d1", DeployStatusSucceeded)
			serving.Spec.Report = &DeployReport{Strategy: &StrategyReport{Kind: StrategyBlueGreen, StandbyDeployID: "d0", StandbyUntil: &until}}
			// the store lists newest first, and GetLastSucceeded answers the first succeeded
			r, v, path := keptFixture(&keptDeploys{all: []*Deploy{serving, standby}})
			r.Reap("proj1", "app1", []string{path})
			if got := v.paths[path]; got != c.kept {
				t.Fatalf("entry present = %v, want %v", got, c.kept)
			}
		})
	}
}

func TestReapDeletesNothingWhenWhatIsKeptCannotBeRead(t *testing.T) {
	r, v, path := keptFixture(&keptDeploys{listErr: errors.New("db down")})
	r.Reap("proj1", "app1", []string{path})
	if !v.paths[path] {
		t.Fatal("an unreadable deploy store must delete nothing")
	}
}

func TestSweepAppReapsASecretOnlyOldDeploysName(t *testing.T) {
	s1 := secretVar("proj1", "app1", "S1")
	s2 := secretVar("proj1", "app1", "S2") // an old deploy names it too, but the app's env still holds it
	r, v, path := keptFixture(&keptDeploys{all: []*Deploy{deployWith("d1", DeployStatusSucceeded), deployWith("d0", DeployStatusSucceeded, s1, s2)}})
	r.SweepApp("proj1", "app1")
	if v.paths[path] {
		t.Fatal("only an old deploy names S1: the sweep must delete it")
	}
	if !v.paths[AppSecretRef("proj1", "app1", "S2").Path] {
		t.Fatal("S2 is still a variable of the app and must stay")
	}
}
