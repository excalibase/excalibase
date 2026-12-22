package apphost

import (
	"errors"
	"slices"
	"strings"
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
	data      map[string]map[string]string
	deleteErr error
	// onGet runs when the entry at exactly this path is read.
	onGetPath string
	onGet     func()
}

func (v *reaperVault) Get(path string) (map[string]string, error) {
	if v.onGet != nil && path == v.onGetPath {
		v.onGet()
	}
	if !v.paths[path] {
		return nil, errors.New("not found")
	}
	if d, ok := v.data[path]; ok {
		return d, nil
	}
	return map[string]string{"value": "v:" + path}, nil
}

func (v *reaperVault) Put(path string, d map[string]string) error {
	v.paths[path] = true
	if v.data == nil {
		v.data = map[string]map[string]string{}
	}
	v.data[path] = d
	return nil
}

func (v *reaperVault) Delete(path string) error {
	if v.deleteErr != nil {
		return v.deleteErr
	}
	delete(v.paths, path)
	delete(v.data, path)
	return nil
}

// entries counts the secret entries, not the reaper's markers.
func (v *reaperVault) entries() int {
	n := 0
	for p := range v.paths {
		if !strings.HasSuffix(p, markerSuffix) {
			n++
		}
	}
	return n
}

// tick moves the reaper's clock on by d.
func tick(r *SecretReaper, d time.Duration) {
	base := r.now()
	r.now = func() time.Time { return base.Add(d) }
}

// settle is a sweep, the grace passing, and the sweep that follows it.
func settle(r *SecretReaper, paths ...string) {
	r.Reap("proj1", "app1", paths)
	tick(r, ReapGrace+time.Second)
	r.Reap("proj1", "app1", paths)
}

// graceless gives a store's reaper a fixed clock and no timers.
func graceless(s Store) *SecretReaper {
	r := s.(*reapingStore).reaper
	r.now = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	r.after = func(time.Duration, func()) {}
	return r
}

func reaperFixture() (*reaperStore, *reaperVault, *App) {
	old := &App{ID: "app1", ProjectID: "proj1", Version: 3, Env: []EnvVar{secretVar("proj1", "app1", "S1"), secretVar("proj1", "app1", "S2")}}
	v := &reaperVault{paths: map[string]bool{AppSecretRef("proj1", "app1", "S1").Path: true, AppSecretRef("proj1", "app1", "S2").Path: true}}
	next := &App{ID: "app1", ProjectID: "proj1", Version: 3, Env: []EnvVar{secretVar("proj1", "app1", "S2")}}
	return &reaperStore{stored: old}, v, next
}

func TestReapingStoreDeletesTheRemovedSecretAndKeepsTheRest(t *testing.T) {
	st, v, next := reaperFixture()
	store := ReapingSecrets(st, v, &keptDeploys{})
	r := graceless(store)
	if err := store.Update(next, 3); err != nil {
		t.Fatal(err)
	}
	tick(r, ReapGrace+time.Second)
	r.Reap("proj1", "app1", []string{AppSecretRef("proj1", "app1", "S1").Path})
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
	if v.entries() != 2 {
		t.Fatalf("a failed write must not delete: %v", v.paths)
	}
}

func TestReapingStoreDeletesNothingWhenTheRowMovedOnSinceTheRead(t *testing.T) {
	st, v, next := reaperFixture()
	st.stored.Version = 4 // another write landed between the caller's read and ours
	if err := ReapingSecrets(st, v, &keptDeploys{}).Update(next, 3); err != nil {
		t.Fatal(err)
	}
	if v.entries() != 2 {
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
	r.after = func(time.Duration, func()) {}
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
			settle(r, path)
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
			settle(r, path)
			if got := v.paths[path]; got != c.kept {
				t.Fatalf("entry present = %v, want %v", got, c.kept)
			}
		})
	}
}

func TestReapDeletesNothingWhenWhatIsKeptCannotBeRead(t *testing.T) {
	r, v, path := keptFixture(&keptDeploys{listErr: errors.New("db down")})
	settle(r, path)
	if !v.paths[path] {
		t.Fatal("an unreadable deploy store must delete nothing")
	}
}

func TestSweepAppReapsASecretOnlyOldDeploysName(t *testing.T) {
	s1 := secretVar("proj1", "app1", "S1")
	s2 := secretVar("proj1", "app1", "S2") // an old deploy names it too, but the app's env still holds it
	r, v, path := keptFixture(&keptDeploys{all: []*Deploy{deployWith("d1", DeployStatusSucceeded), deployWith("d0", DeployStatusSucceeded, s1, s2)}})
	r.SweepApp("proj1", "app1")
	tick(r, ReapGrace+time.Second)
	r.SweepApp("proj1", "app1")
	if v.paths[path] {
		t.Fatal("only an old deploy names S1: the sweep must delete it")
	}
	if !v.paths[AppSecretRef("proj1", "app1", "S2").Path] {
		t.Fatal("S2 is still a variable of the app and must stay")
	}
}

// The vault records no write time, so a re-added value must be told apart from the removed one by what the
// reaper itself marked.
func TestReapNeverDeletesAValueTheCustomerRewroteAfterTheMark(t *testing.T) {
	r, v, path := keptFixture(&keptDeploys{})
	r.Reap("proj1", "app1", []string{path}) // the PATCH that removed S1: marked, still there
	if !v.paths[path] {
		t.Fatal("the first sight of an unreferenced entry must not delete it")
	}
	tick(r, 5*24*time.Hour)
	// the customer adds S1 again: the value is saved first, the app a moment later
	v.data[path] = map[string]string{"value": "new-secret"}
	r.Reap("proj1", "app1", []string{path}) // a sweep lands between the two steps
	if got, err := v.Get(path); err != nil || got["value"] != "new-secret" {
		t.Fatalf("the sweep deleted the customer's new value: %v %v", got, err)
	}
	tick(r, ReapGrace/2)
	r.Reap("proj1", "app1", []string{path})
	if !v.paths[path] {
		t.Fatal("a value written again starts its grace over")
	}
}

func TestReapDeletesOnlyAfterTheGrace(t *testing.T) {
	r, v, path := keptFixture(&keptDeploys{})
	r.Reap("proj1", "app1", []string{path})
	tick(r, ReapGrace-time.Second)
	r.Reap("proj1", "app1", []string{path})
	if !v.paths[path] {
		t.Fatal("deleted inside the grace")
	}
	tick(r, ReapGrace)
	r.Reap("proj1", "app1", []string{path})
	if v.paths[path] || v.paths[path+markerSuffix] {
		t.Fatal("the entry and its marker must be gone once the grace has passed")
	}
}

func TestReapLooksAgainWhenTheGraceEnds(t *testing.T) {
	r, _, path := keptFixture(&keptDeploys{})
	var delay time.Duration
	r.after = func(d time.Duration, _ func()) { delay = d }
	r.Reap("proj1", "app1", []string{path})
	if delay <= ReapGrace {
		t.Fatalf("a path inside its grace must be looked at once it ends, scheduled after %v", delay)
	}
}

func TestReapDropsTheMarkerOfAVariableTheAppHoldsAgain(t *testing.T) {
	r, v, path := keptFixture(&keptDeploys{})
	r.Reap("proj1", "app1", []string{path})
	if !v.paths[path+markerSuffix] {
		t.Fatal("no marker written")
	}
	st := r.apps.(*reaperStore)
	st.stored.Env = append(st.stored.Env, secretVar("proj1", "app1", "S1"))
	r.Reap("proj1", "app1", []string{path})
	if v.paths[path+markerSuffix] || !v.paths[path] {
		t.Fatal("a referenced entry stays and loses its marker")
	}
}

// The app is saved with the variable again after the sweep read what is kept and before it deletes.
func TestReapLooksOnceMoreRightBeforeItDeletes(t *testing.T) {
	r, v, path := keptFixture(&keptDeploys{})
	r.Reap("proj1", "app1", []string{path})
	tick(r, ReapGrace+time.Second)
	st := r.apps.(*reaperStore)
	v.onGetPath = path
	v.onGet = func() { st.stored.Env = append(st.stored.Env, secretVar("proj1", "app1", "S1")) }
	r.Reap("proj1", "app1", []string{path})
	if !v.paths[path] {
		t.Fatal("deleted a value the app now names")
	}
}

func TestSavingTheAppDropsTheMarkersOfItsSecretVariables(t *testing.T) {
	st, v, next := reaperFixture()
	store := ReapingSecrets(st, v, &keptDeploys{})
	graceless(store)
	marker := AppSecretRef("proj1", "app1", "S2").Path + markerSuffix
	v.paths[marker] = true
	if err := store.Update(next, 3); err != nil {
		t.Fatal(err)
	}
	if v.paths[marker] {
		t.Fatal("S2 is a variable of the saved app: its marker must go")
	}
}
