package apphost

import (
	"fmt"
	"log"
	"strings"
	"time"
)

// reapDeployWindow is how many of an app's latest deploys a sweep reads for
// secret paths that may have lost their last reference.
const reapDeployWindow = 100

// SecretReaper deletes the vault entry of a secret variable once nothing the
// platform may still render points at it (EXC-1105). A deploy freezes its env
// with the secret's vault path, and the platform renders a frozen config again
// without asking the customer: the automatic restore after a failed deploy
// (the newest succeeded deploy), a canary's promote (the canary deploy), and a
// switch back inside a blue-green standby window (the standby deploy). Those
// are the deploys it keeps; an entry is deleted when none of them, and not the
// app's own env, names it. A redeploy of an older deploy by hand is not kept:
// it finds the value gone and the deploy fails before it reaches the cluster.
type SecretReaper struct {
	vault   SecretDeleter
	deploys DeployStore
	apps    Store
	now     func() time.Time
}

// NewSecretReaper reads the app from apps and its deploys from deploys.
func NewSecretReaper(vault SecretDeleter, deploys DeployStore, apps Store) *SecretReaper {
	return &SecretReaper{vault: vault, deploys: deploys, apps: apps, now: time.Now}
}

// Reap deletes each of the candidate paths no kept deploy and no variable of
// the app names. When what is kept cannot be read it deletes nothing: the
// entry stays until the next sweep.
func (r *SecretReaper) Reap(projectID, appID string, candidates []string) {
	if len(candidates) == 0 {
		return
	}
	kept, err := r.keptPaths(projectID, appID)
	if err != nil {
		log.Printf("app %s: removed secret variables stay in the vault until the next sweep: %v", appID, err)
		return
	}
	for _, path := range candidates {
		if kept[path] {
			continue
		}
		if err := r.vault.Delete(path); err != nil {
			log.Printf("app %s: could not delete the vault entry of a removed secret variable: %v", appID, err)
		}
	}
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
