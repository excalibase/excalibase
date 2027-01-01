package apphost

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
	"sort"
	"strings"
	"time"
)

// reapDeployWindow is how many of an app's latest deploys a sweep reads for
// secret paths that may have lost their last reference.
const reapDeployWindow = 100

// SecretVault is the vault the reaper reads and deletes in. It writes nothing there.
type SecretVault interface {
	Get(path string) (map[string]string, error)
	Delete(path string) error
}

// ReapGrace is how long a secret must stay unreferenced, with the same value, before its entry is deleted.
// The vault records no write time, so the reaper keeps its own, in ReapMarks: the first sweep that finds the
// entry unreferenced marks it, and a later sweep deletes only when the mark is this old and the value is still
// the one marked. A variable is saved in two steps (its value first, then the app), and the grace is far longer
// than the gap between them.
const ReapGrace = 2 * time.Minute

// SecretReaper deletes the vault entry of a secret variable once nothing the
// platform may still render points at it (EXC-1105). A deploy freezes its env
// with the secret's vault path, and the platform renders a frozen config again
// without asking the customer: the automatic restore after a failed deploy
// (the newest succeeded deploy), a canary's promote (the canary deploy), and a
// switch back inside a blue-green standby window (the standby deploy). Those
// are the deploys it keeps; an entry is deleted when none of them, and not the
// app's own env, names it, and it has stayed so for ReapGrace. A redeploy of an
// older deploy by hand is not kept: the redeploy is refused and names the variable.
type SecretReaper struct {
	vault   SecretVault
	marks   ReapMarks
	deploys DeployStore
	apps    Store
	now     func() time.Time
	after   func(d time.Duration, f func())
}

// NewSecretReaper reads the app from apps and its deploys from deploys.
func NewSecretReaper(vault SecretVault, marks ReapMarks, deploys DeployStore, apps Store) *SecretReaper {
	return &SecretReaper{vault: vault, marks: marks, deploys: deploys, apps: apps, now: time.Now,
		after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
}

// WithClock replaces the clock and the timer that looks again when a grace ends; for tests that must not wait.
func (r *SecretReaper) WithClock(now func() time.Time, after func(time.Duration, func())) *SecretReaper {
	r.now, r.after = now, after
	return r
}

// Reap handles each candidate path. One a kept deploy or the app's env names is left alone (and loses its
// mark). One nothing names is marked; once marked for ReapGrace with its value unchanged, it is deleted.
// A path still inside its grace is looked at again when the grace ends. When what is kept cannot be read it
// deletes nothing: the entry stays until the next sweep.
func (r *SecretReaper) Reap(projectID, appID string, candidates []string) {
	if len(candidates) == 0 {
		return
	}
	kept, err := r.keptPaths(projectID, appID)
	if err != nil {
		log.Printf("app %s: removed secret variables stay in the vault until the next sweep: %v", appID, err)
		return
	}
	var waiting []string
	prefix := AppSecretPrefix(projectID, appID)
	for _, path := range candidates {
		if !strings.HasPrefix(path, prefix) {
			continue // not this app's own secret: never touched here
		}
		if kept[path] {
			r.dropMark(projectID, appID, path)
			continue
		}
		if r.markOrDelete(projectID, appID, path) {
			waiting = append(waiting, path)
		}
	}
	if len(waiting) > 0 {
		r.after(ReapGrace+time.Second, func() { r.Reap(projectID, appID, waiting) })
	}
}

// Release drops the marks of the secrets app's variables hold: a variable saved again starts over.
func (r *SecretReaper) Release(app *App) {
	for _, path := range secretPaths(app.Env, AppSecretPrefix(app.ProjectID, app.ID)) {
		r.dropMark(app.ProjectID, app.ID, path)
	}
}

// markOrDelete reports true while the path is still inside its grace.
func (r *SecretReaper) markOrDelete(projectID, appID, path string) (waiting bool) {
	value, err := r.vault.Get(path)
	if err != nil {
		r.dropMark(projectID, appID, path) // nothing stored (or unreadable): there is nothing to delete now
		return false
	}
	mark, err := r.marks.Get(projectID, appID, path)
	if err != nil {
		log.Printf("app %s: removed secret variables stay until the next sweep: %v", appID, err)
		return false
	}
	if mark == nil || mark.Digest != digestOf(mark.Salt, value) {
		// first sight, or the value was written again since: the grace starts over
		return r.startGrace(projectID, appID, path, value)
	}
	if r.now().Sub(mark.Since) < ReapGrace {
		return true
	}
	if again, err := r.keptPaths(projectID, appID); err != nil || again[path] {
		return false
	}
	if err := r.vault.Delete(path); err != nil {
		log.Printf("app %s: could not delete the vault entry of a removed secret variable: %v", appID, err)
		return false
	}
	r.dropMark(projectID, appID, path)
	return false
}

func (r *SecretReaper) startGrace(projectID, appID, path string, value map[string]string) bool {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		log.Printf("app %s: could not mark a removed secret variable: %v", appID, err)
		return false
	}
	saltText := hex.EncodeToString(salt)
	mark := ReapMark{Since: r.now().UTC(), Salt: saltText, Digest: digestOf(saltText, value)}
	if err := r.marks.Put(projectID, appID, path, mark); err != nil {
		log.Printf("app %s: could not mark a removed secret variable: %v", appID, err)
		return false
	}
	return true
}

func (r *SecretReaper) dropMark(projectID, appID, path string) {
	if err := r.marks.Delete(projectID, appID, path); err != nil {
		log.Printf("app %s: could not drop a reap mark: %v", appID, err)
	}
}

// digestOf is a salted fingerprint of a stored value, kept in the mark so a rewrite of the entry is noticed.
func digestOf(salt string, value map[string]string) string {
	keys := make([]string, 0, len(value))
	for k := range value {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s;", len(salt), salt)
	for _, k := range keys {
		fmt.Fprintf(h, "%d:%s=%d:%s;", len(k), k, len(value[k]), value[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// SweepApp reaps every secret the app's recent deploys name that nothing kept
// names any more. It runs when a deploy of the app succeeds: that is when the
// previous deploy stops being the restore target.
func (r *SecretReaper) SweepApp(projectID, appID string) {
	history, err := r.deploys.ListByApp(projectID, appID, reapDeployWindow)
	if err != nil {
		log.Printf("app %s: read the deploys for the secret sweep: %v", appID, err)
		return
	}
	prefix := AppSecretPrefix(projectID, appID)
	var candidates []string
	for _, deploy := range history {
		for _, path := range secretPaths(deploy.Config.Env, prefix) {
			if !containsPath(candidates, path) {
				candidates = append(candidates, path)
			}
		}
	}
	r.Reap(projectID, appID, candidates)
}

// keptPaths is every vault path a render the platform may still make names.
func (r *SecretReaper) keptPaths(projectID, appID string) (map[string]bool, error) {
	app, err := r.apps.Get(projectID, appID)
	if err != nil {
		return nil, fmt.Errorf("read the app: %w", err)
	}
	if app == nil {
		return nil, fmt.Errorf("the app is gone")
	}
	kept := map[string]bool{}
	mark := func(env []EnvVar) {
		for _, path := range secretPaths(env, "") {
			kept[path] = true
		}
	}
	mark(app.Env)
	running, err := r.deploys.GetLastSucceeded(projectID, appID)
	if err != nil {
		return nil, fmt.Errorf("read the running deploy: %w", err)
	}
	if running != nil {
		mark(running.Config.Env)
		if err := r.markStandby(projectID, appID, running, mark); err != nil {
			return nil, err
		}
	}
	newest, err := r.deploys.GetLatest(projectID, appID)
	if err != nil {
		return nil, fmt.Errorf("read the newest deploy: %w", err)
	}
	// Its copies may be the ones a start brings back.
	if newest != nil && newest.EndedByAppPause() {
		mark(newest.Config.Env)
	}
	inFlight, err := r.inFlight(projectID, appID)
	if err != nil {
		return nil, err
	}
	for _, deploy := range inFlight {
		mark(deploy.Config.Env)
	}
	return kept, nil
}

// markStandby marks the deploy a blue-green switch left warm, while its standby
// window is open: a switch back renders it from its frozen config.
func (r *SecretReaper) markStandby(projectID, appID string, running *Deploy, mark func([]EnvVar)) error {
	report := running.Spec.Report
	if report == nil || report.Strategy == nil || report.Strategy.StandbyDeployID == "" {
		return nil
	}
	until := report.Strategy.StandbyUntil
	if until != nil && !r.now().Before(*until) {
		return nil
	}
	standby, err := r.deploys.Get(projectID, appID, report.Strategy.StandbyDeployID)
	if err != nil {
		return fmt.Errorf("read the standby deploy: %w", err)
	}
	if standby != nil {
		mark(standby.Config.Env)
	}
	return nil
}

// inFlight is the app's pending and rolling deploys and its running canaries.
func (r *SecretReaper) inFlight(projectID, appID string) ([]*Deploy, error) {
	var out []*Deploy
	for _, list := range []func() ([]*Deploy, error){r.deploys.ListUnfinished, r.deploys.ListCanaries} {
		deploys, err := list()
		if err != nil {
			return nil, fmt.Errorf("read the deploys in flight: %w", err)
		}
		for _, deploy := range deploys {
			if deploy.ProjectID == projectID && deploy.AppID == appID {
				out = append(out, deploy)
			}
		}
	}
	return out, nil
}

// secretPaths is the vault path of every secret variable in env that starts
// with prefix.
func secretPaths(env []EnvVar, prefix string) []string {
	var out []string
	for _, v := range env {
		if v.Kind == KindSecret && v.Secret != nil && strings.HasPrefix(v.Secret.Path, prefix) {
			out = append(out, v.Secret.Path)
		}
	}
	return out
}
