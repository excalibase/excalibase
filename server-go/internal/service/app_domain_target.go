package service

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// targetReadTimeout bounds asking where a renamed app answers, for a page that shows it.
const targetReadTimeout = 2 * time.Second

// asServed is the app under the name its copies carry: a rename reaches them only with the next deploy, and until then
// its address, its domains' routes and their certificates are under the earlier one (EXC-1625).
func (s *AppDomainService) asServed(ctx context.Context, app *apphost.App) (*apphost.App, error) {
	name, err := s.leases.AppServedName(ctx, app.ProjectID, app.ID, app.Name)
	if err != nil {
		return nil, fmt.Errorf("read the name the app is served under: %w", err)
	}
	served := *app
	served.Name = name
	return &served, nil
}

// targetShown is the address a domain must point at: the one the app answers at. It is empty while that cannot be read,
// since an address that does not answer is worse than none.
func (s *AppDomainService) targetShown(ctx context.Context, app *apphost.App) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, targetReadTimeout)
	defer cancel()
	served, err := s.asServed(ctx, app)
	if err != nil {
		log.Printf("app %s/%s: the address its domains point at: %v", app.ProjectID, app.ID, err)
		return "", nil
	}
	return s.route.Hostname(served.Name, app.ProjectID)
}

// cnameNamed is whose address a CNAME names.
type cnameNamed int

const (
	namesNoApp cnameNamed = iota
	namesThisApp
	// namesOtherApp: it is this app's address, but another app, renamed since, still answers there.
	namesOtherApp
)

// cnameNames is whose address got is, for an app as served at target. This app's are target, those its earlier deploys
// had and that of its stored name, which its next deploy takes: the edge routes a domain by its own name, so an earlier
// address still leads here. None of them counts while it is another app's.
func (s *AppDomainService) cnameNames(ctx context.Context, app *apphost.App, got, target string) (cnameNamed, error) {
	if got == "" {
		return namesNoApp, nil
	}
	if got == target {
		// An app that only carries the name proves nothing: one that never ran must not take the domain of the one that answers.
		taken, err := s.otherAppAt(ctx, app, got, false)
		if err != nil || taken {
			return namesOtherApp, err
		}
		return namesThisApp, nil
	}
	ours, err := s.hadAddress(app, got)
	if err != nil || !ours {
		return namesNoApp, err
	}
	taken, err := s.otherAppAt(ctx, app, got, true)
	if err != nil || taken {
		return namesNoApp, err
	}
	return namesThisApp, nil
}

// hadAddress is whether host was the app's at an earlier deploy, or will be at its next one.
func (s *AppDomainService) hadAddress(app *apphost.App, host string) (bool, error) {
	had, err := s.leases.deploys.HasDeployedURL(app.ProjectID, app.ID, s.route.HostURL(host))
	if err != nil || had {
		return had, err
	}
	stored, err := s.leases.lookupApp(app.ProjectID, app.ID)
	if err != nil {
		return false, err
	}
	return s.isHostOf(stored.Name, app.ProjectID, host), nil
}

// otherAppAt is whether another app of the project, renamed since, still answers at host; with byName also whether one
// carries the name of host.
func (s *AppDomainService) otherAppAt(ctx context.Context, app *apphost.App, host string, byName bool) (bool, error) {
	others, err := s.apps.List(app.ProjectID)
	if err != nil {
		return false, fmt.Errorf("list the project's apps: %w", err)
	}
	for _, other := range others {
		if other.ID == app.ID {
			continue
		}
		if s.isHostOf(other.Name, app.ProjectID, host) {
			if byName {
				return true, nil
			}
			continue // it only carries the name
		}
		served, err := s.asServed(ctx, other)
		if err != nil {
			return false, err
		}
		if s.isHostOf(served.Name, app.ProjectID, host) {
			return true, nil
		}
	}
	return false, nil
}

func (s *AppDomainService) isHostOf(name, projectID, host string) bool {
	own, err := s.route.Hostname(name, projectID)
	return err == nil && own == host
}
