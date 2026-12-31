package sites

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

// UnrouteProjectSites stops serving a project scheduled for deletion: the
// router forgets each hostname, while the Workers and their deploy history
// stay for a cancelled deletion.
func (s *Service) UnrouteProjectSites(ctx context.Context, projectID string) error {
	held, err := s.projectSitesForRouting(ctx, projectID)
	if err != nil {
		return err
	}
	cdnCtx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	return eachSite(cdnCtx, held, func(ctx context.Context, site *Site) error {
		return errors.Join(s.unrouteSite(ctx, site), s.routeSitePreviews(ctx, site, false))
	})
}

// eachSite does one thing to every site and joins the failures: a site that fails or hangs holds up no other.
func eachSite(ctx context.Context, held []*Site, do func(context.Context, *Site) error) error {
	var failures []error
	// Another order each time: when many hang, the time of one pass is up before the last, and the next begins elsewhere.
	for _, i := range rand.Perm(len(held)) {
		site := held[i]
		siteCtx, cancel := context.WithTimeout(ctx, reconcileSiteTimeout)
		failures = append(failures, do(siteCtx, site))
		cancel()
	}
	return errors.Join(failures...)
}

// unrouteSiteHostnames forgets every proven custom hostname of the site in
// the router; they stay on the zone for a cancelled deletion. An unproven
// claim was never routed, and the name may be another project's.
func (s *Service) unrouteSiteHostnames(ctx context.Context, site *Site) error {
	if s.options.Hostnames == nil {
		return nil
	}
	held, err := s.options.Hostnames.ListHostnames(ctx, site.ProjectID, site.ID)
	if err != nil {
		return err
	}
	for _, hostname := range held {
		if hostname.VerifiedAt == nil {
			continue
		}
		if err := s.publisher.DeleteKV(ctx, hostname.Hostname); err != nil {
			return publishFailure(site, stepUnroute, err)
		}
	}
	return nil
}

// RouteProjectSites serves again every site of the project with a live deploy.
// The cancel calling it holds the project's lifecycle lease and has not yet
// written the project's status, so its custom hostnames are checked again
// and routed as if the project serves.
func (s *Service) RouteProjectSites(ctx context.Context, projectID string) error {
	held, err := s.projectSitesForRouting(ctx, projectID)
	if err != nil {
		return err
	}
	cdnCtx, cancel := context.WithTimeout(ctx, publishTimeout)
	defer cancel()
	return eachSite(cdnCtx, held, func(ctx context.Context, site *Site) error {
		return errors.Join(s.routeLive(ctx, site), s.routeSitePreviews(ctx, site, true))
	})
}

// routeLive routes one site with a live deploy that may be served, and its custom hostnames.
func (s *Service) routeLive(ctx context.Context, site *Site) error {
	if site.LiveDeployID == "" || !s.servable(ctx, site) {
		return nil
	}
	entry, err := s.routeEntryFor(ctx, site)
	if err != nil {
		return err
	}
	if err := s.publisher.PutKV(ctx, site.Hostname, entry); err != nil {
		return publishFailure(site, stepRoute, err)
	}
	return s.routeSiteHostnames(ctx, site)
}

// projectSitesForRouting lists the project's sites; holding any without a
// Cloudflare account to reach them is an error, never a silent success.
func (s *Service) projectSitesForRouting(ctx context.Context, projectID string) ([]*Site, error) {
	held, err := s.store.List(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if len(held) > 0 && !s.Available() {
		return nil, fmt.Errorf("%w: the project has %d sites this install cannot reach", ErrSitesUnavailable, len(held))
	}
	return held, nil
}

// routeSiteHostnames checks the site's custom hostnames under its lease, then routes the active ones.
func (s *Service) routeSiteHostnames(ctx context.Context, site *Site) error {
	if s.options.Hostnames == nil || s.options.CustomDomains == nil {
		return nil
	}
	lease, err := s.claim(ctx, site)
	if err != nil {
		return err
	}
	defer lease.release()
	return s.refreshSiteHostnames(ctx, site, routing{serving: assumeServing, live: true})
}

// reconcileSiteTimeout bounds routing one site on or off: a KV write and its custom hostnames.
const reconcileSiteTimeout = time.Minute

// servable is whether the router may send traffic to the site's Worker: a
// server site only while server sites are on, so switching them off stops their code.
func (s *Service) servable(ctx context.Context, site *Site) bool {
	if s.options.OrgGuard.CheckServingUnlessAdmin(ctx, site.ProjectID) != nil {
		return false
	}
	return site.Kind != KindServer || s.serverSitesOn(ctx)
}

// ReconcileServerSites routes every live server site while server sites are on
// and the router binds the outbound Worker, and unroutes all of them otherwise.
// It runs on a timer, so neither a replica still on during a rollout nor a
// router redeployed without the outbound Worker leaves one served. Every site
// is tried; the failures are joined.
func (s *Service) ReconcileServerSites(ctx context.Context) error {
	if !s.Available() {
		return nil
	}
	held, err := s.store.ListServerSites(ctx)
	if err != nil {
		return err
	}
	// Routed only while the router still sends their requests through the outbound Worker.
	serve := s.serverSitesOn(ctx) && s.checkOutbound(ctx, true) == nil
	var failures []error
	for _, site := range held {
		if err := s.reconcileInTime(ctx, site, serve); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(append(failures, s.unrouteSuspended(ctx)...)...)
}

// reconcileInTime gives each site its own time, so one slow answer leaves no other site routed.
func (s *Service) reconcileInTime(ctx context.Context, site *Site, serve bool) error {
	siteCtx, cancel := context.WithTimeout(ctx, reconcileSiteTimeout)
	defer cancel()
	return s.reconcileServerSite(siteCtx, site, serve)
}

func (s *Service) reconcileServerSite(ctx context.Context, site *Site, serve bool) error {
	if !serve {
		return s.unrouteSite(ctx, site)
	}
	// A suspended owner's site is taken off the router, not just left alone:
	// the timer is what keeps it off once anything routed it again (EXC-845).
	if errors.Is(s.options.OrgGuard.CheckServingFreshUnlessAdmin(ctx, site.ProjectID), orgguard.ErrOrgSuspended) {
		return s.unrouteSite(ctx, site)
	}
	serving, err := s.projectServing(ctx, site.ProjectID)
	if err != nil || !serving || site.LiveDeployID == "" {
		return err
	}
	entry, err := s.routeEntryFor(ctx, site)
	if err != nil {
		return err
	}
	if err := s.publisher.PutKV(ctx, site.Hostname, entry); err != nil {
		return publishFailure(site, stepRoute, err)
	}
	return s.routeSiteHostnames(ctx, site)
}

// unrouteSite takes the site's hostname and its proven custom hostnames off the router.
func (s *Service) unrouteSite(ctx context.Context, site *Site) error {
	if err := s.publisher.DeleteKV(ctx, site.Hostname); err != nil {
		return publishFailure(site, stepUnroute, err)
	}
	return s.unrouteSiteHostnames(ctx, site)
}

// unrouteSuspended takes every site and preview of a suspended owner off the
// router, static ones included: the suspension unrouted them once, and this
// keeps them off however they got routed again (a deploy that raced it, a
// hostname check, an admin). Each failure is returned; every site is tried.
func (s *Service) unrouteSuspended(ctx context.Context) []error {
	all, err := s.store.ListSites(ctx)
	if err != nil {
		return []error{err}
	}
	var failures []error
	for _, site := range all {
		// Fresh: the sweep runs every ten minutes, so a cached answer would leave a site
		// another replica suspended routed until the pass after.
		if !errors.Is(s.options.OrgGuard.CheckServingFresh(ctx, site.ProjectID), orgguard.ErrOrgSuspended) {
			continue
		}
		siteCtx, cancel := context.WithTimeout(ctx, reconcileSiteTimeout)
		err := s.unrouteSite(siteCtx, site)
		if err == nil {
			err = s.routeSitePreviews(siteCtx, site, false)
		}
		cancel()
		if err != nil {
			failures = append(failures, err)
		}
	}
	return failures
}
