package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/freelimits"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/google/uuid"
)

// ErrDomainNotPointed refuses a domain whose CNAME does not name the app's own hostname.
var ErrDomainNotPointed = errors.New("the domain's CNAME does not point at the app")

// ErrDomainOnInternalService refuses a custom domain for an app with no public route (EXC-525).
var ErrDomainOnInternalService = errors.New("an internal service has no public route, so it cannot serve a custom domain")

const (
	// domainIssueOverdue is how long a certificate may stay unissued before the person is told: an
	// HTTP-01 challenge that cannot be reached stays pending for ever and never reads as failed.
	domainIssueOverdue = 30 * time.Minute
	// domainSweepTimeout bounds one domain's lookups and writes, so one that hangs does not stop the rest.
	domainSweepTimeout = 30 * time.Second
	// domainRetryEvery is the most often an errored ACME attempt is replaced: its request must be this
	// old. The certificate authority limits failed validations per hostname per hour.
	domainRetryEvery = time.Hour
	// attemptFailedPrefix starts the reason given for an ACME attempt that ended in error.
	attemptFailedPrefix = "the last attempt to get a certificate for "
)

// OperationDomain names the lease a custom-domain change takes on its app.
const OperationDomain ProjectOperation = "custom domain change"

type CNAMEResolver interface {
	CNAME(ctx context.Context, host string) (string, error)
}

// DomainView is a domain as the API shows it, with the CNAME target it must point at.
type DomainView struct {
	apphost.Domain
	CNAMETarget string `json:"cnameTarget"`
}

// AppDomainService attaches customers' own domains to their apps. A domain is
// routed only once its CNAME is seen pointing at the app's own hostname, and
// that is checked again daily.
type AppDomainService struct {
	apps      apphost.Store
	domains   apphost.DomainStore
	runtime   AppRuntime
	instances storage.InstanceStore
	dns       CNAMEResolver
	leases    *AppDeployService
	route     apphost.Route
	opts      k8s.AppDomainOptions
	now       func() time.Time
	// platformHosts are the install's own hosts; no app may take one as a custom domain (EXC-1098).
	platformHosts []string
	// planLimit is how many custom domains an app of the project's plan may hold.
	planLimit PlanDomainLimit
	// loggedCauses is the last raw certificate cause logged for each hostname.
	loggedCauses sync.Map
}

// PlanDomainLimit answers how many custom domains one app of the project's plan may hold; 0 is no plan limit.
type PlanDomainLimit interface {
	DomainsPerApp(ctx context.Context, projectID string) int
}

// resolverDomainLimit reads the limit from the plan table, which holds an unreadable plan to Free.
type resolverDomainLimit struct{ limits *freelimits.Resolver }

func (r resolverDomainLimit) DomainsPerApp(ctx context.Context, projectID string) int {
	return r.limits.ForProject(ctx, projectID).MaxDomainsPerApp
}

func NewAppDomainService(apps apphost.Store, domains apphost.DomainStore, runtime AppRuntime, instances storage.InstanceStore,
	dns CNAMEResolver, leases *AppDeployService, route apphost.Route, opts k8s.AppDomainOptions, platformHosts []string) *AppDomainService {
	return &AppDomainService{apps: apps, domains: domains, runtime: runtime, instances: instances, dns: dns,
		leases: leases, route: route, opts: opts, now: func() time.Time { return time.Now().UTC() },
		platformHosts: platformHosts, planLimit: resolverDomainLimit{limits: leases.limits}}
}

func (s *AppDomainService) Add(ctx context.Context, projectID, appID, hostname string) (*DomainView, error) {
	app, err := s.leases.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	if app.Internal {
		return nil, ErrDomainOnInternalService
	}
	host, err := apphost.NormalizeCustomDomain(hostname, s.route.Domain)
	if err != nil {
		return nil, err
	}
	if err := apphost.CheckPlatformHost(host, s.platformHosts); err != nil {
		return nil, err
	}
	domain := &apphost.Domain{ID: uuid.NewString(), ProjectID: projectID, AppID: appID, Hostname: host,
		Status: apphost.DomainPending, CreatedAt: s.now()}
	if err := s.domains.Add(domain, s.domainLimit(ctx, projectID)); err != nil {
		return nil, err
	}
	target, err := s.targetShown(ctx, app)
	if err != nil {
		return nil, err
	}
	return domainView(domain, target), nil
}

// domainLimit is how many domains a new one may join: the plan's number, never more than the fixed per-app cap.
func (s *AppDomainService) domainLimit(ctx context.Context, projectID string) int {
	if plan := s.planLimit.DomainsPerApp(ctx, projectID); plan > 0 && plan < apphost.MaxDomainsPerApp {
		return plan
	}
	return apphost.MaxDomainsPerApp
}

func (s *AppDomainService) List(ctx context.Context, projectID, appID string) ([]*DomainView, error) {
	app, err := s.leases.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	domains, err := s.domains.List(projectID, appID)
	if err != nil {
		return nil, err
	}
	target, err := s.targetShown(ctx, app)
	if err != nil {
		return nil, err
	}
	views := make([]*DomainView, 0, len(domains))
	for _, domain := range domains {
		views = append(views, domainView(domain, target))
	}
	return views, nil
}

// view shows a domain of an app that lookup read under the name it is served by.
func (s *AppDomainService) view(app *apphost.App, domain *apphost.Domain) (*DomainView, error) {
	target, err := s.route.Hostname(app.Name, app.ProjectID)
	if err != nil {
		return nil, err
	}
	return domainView(domain, target), nil
}

func domainView(domain *apphost.Domain, target string) *DomainView {
	view := &DomainView{Domain: *domain, CNAMETarget: target}
	view.FailureReason = shownReason(view.FailureReason, view.Status, target)
	return view
}

// Verify routes the domain once its CNAME names the app's own hostname. A
// pending claim holds nothing, so only this proof decides who gets a hostname.
func (s *AppDomainService) Verify(ctx context.Context, projectID, appID, id string) (*DomainView, error) {
	release, err := s.leases.holdAppForDeploy(ctx, projectID, appID)
	if err != nil {
		return nil, err
	}
	defer release()
	app, domain, err := s.lookup(ctx, projectID, appID, id)
	if err != nil {
		return nil, err
	}
	if apphost.DomainRoutable(domain.Status) {
		return s.view(app, domain)
	}
	if err := s.proveOwnership(ctx, app, domain); err != nil {
		return nil, err
	}
	if err := s.domains.Verify(projectID, appID, id, s.now()); err != nil {
		return nil, err
	}
	if err := s.publish(ctx, app, domain); err != nil {
		return nil, err
	}
	domain, err = s.domains.Get(projectID, appID, id)
	if err != nil {
		return nil, storage.ReadFailed("the domain", err)
	}
	if domain == nil {
		return nil, fmt.Errorf("read domain: %w", apphost.ErrDomainNotFound)
	}
	return s.view(app, domain)
}

// publish lists a verified domain's origin and writes its route. A failure puts the domain back to pending, but
// only without its origin: the sweep visits routed domains alone, so one whose release failed stays routed.
func (s *AppDomainService) publish(ctx context.Context, app *apphost.App, domain *apphost.Domain) error {
	owner := appDomainOwner(app.ID, domain.ID)
	err := s.leases.addOrigin(ctx, app.ProjectID, "https://"+domain.Hostname, owner)
	if err == nil {
		err = s.SyncApp(ctx, "", app)
	}
	if err == nil {
		return nil
	}
	if released := s.leases.releaseOrigins(ctx, app.ProjectID, owner); released != nil {
		return errors.Join(err, released)
	}
	return errors.Join(err, s.domains.SetStatus(domain.ID, apphost.DomainPending, routeNotWrittenReason, 0, s.now()))
}

// proveOwnership records why a domain is not yet proven; a lookup that failed says nothing either way.
func (s *AppDomainService) proveOwnership(ctx context.Context, app *apphost.App, domain *apphost.Domain) error {
	target, err := s.route.Hostname(app.Name, app.ProjectID)
	if err != nil {
		return err
	}
	got, err := s.dns.CNAME(ctx, domain.Hostname)
	if err != nil {
		return fmt.Errorf("look up the CNAME of %s: %w", domain.Hostname, err)
	}
	named, err := s.cnameNames(ctx, app, got, target)
	if err != nil {
		return err
	}
	var reason string
	switch {
	case named == namesThisApp:
		return nil
	case named == namesOtherApp:
		reason = addressInUseReason(target)
	case got == "":
		reason = fmt.Sprintf("%s has no CNAME; add one pointing at %s", domain.Hostname, target)
	default:
		reason = fmt.Sprintf("%s has a CNAME to %s, not %s", domain.Hostname, got, target)
	}
	if err := s.domains.SetStatus(domain.ID, apphost.DomainPending, reason, 0, s.now()); err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", ErrDomainNotPointed, reason)
}

func (s *AppDomainService) Remove(ctx context.Context, projectID, appID, id string) error {
	release, err := s.leases.holdAppForDeploy(ctx, projectID, appID)
	if err != nil {
		return err
	}
	defer release()
	app, _, err := s.lookup(ctx, projectID, appID, id)
	if err != nil {
		return err
	}
	if err := s.leases.releaseOrigins(ctx, projectID, appDomainOwner(appID, id)); err != nil {
		return err
	}
	if err := s.domains.Delete(projectID, appID, id); err != nil {
		return err
	}
	return s.SyncApp(ctx, "", app)
}

// lookup is the domain, and its app under the name it is served by.
func (s *AppDomainService) lookup(ctx context.Context, projectID, appID, id string) (*apphost.App, *apphost.Domain, error) {
	app, err := s.leases.lookupApp(projectID, appID)
	if err != nil {
		return nil, nil, err
	}
	domain, err := s.domains.Get(projectID, appID, id)
	if err != nil {
		return nil, nil, err
	}
	if domain == nil {
		return nil, nil, apphost.ErrDomainNotFound
	}
	if app, err = s.asServed(ctx, app); err != nil {
		return nil, nil, err
	}
	return app, domain, nil
}

// SyncApp makes the app's domain routes exactly its routable domains, under
// its current name. An empty namespace is looked up; a project without one
// has nothing to route.
func (s *AppDomainService) SyncApp(ctx context.Context, namespace string, app *apphost.App) error {
	if namespace == "" {
		inst, err := s.instances.FindByProjectID(app.ProjectID)
		if err != nil {
			return fmt.Errorf(lookUpNamespaceFormat, err)
		}
		if inst == nil || inst.Namespace == "" {
			return nil
		}
		namespace = inst.Namespace
	}
	domains, err := s.domains.List(app.ProjectID, app.ID)
	if err != nil {
		return err
	}
	hosts := []string{}
	for _, domain := range domains {
		if apphost.DomainRoutable(domain.Status) && !app.Internal {
			hosts = append(hosts, domain.Hostname)
		}
	}
	opts := s.opts
	opts.Route.DenyWebSocket = s.leases.limits.ForProject(ctx, app.ProjectID).DenyWebSocket
	return s.runtime.SyncAppDomains(ctx, namespace, app, hosts, opts)
}

// HostCertificateNone: the app's hostname has no certificate yet (never deployed), or none at all (internal).
const HostCertificateNone = "none"

// HostCertificateView is the app's own hostname's certificate, in a custom domain's status words.
type HostCertificateView struct {
	Hostname      string `json:"hostname,omitempty"`
	Status        string `json:"status"`
	FailureReason string `json:"failureReason,omitempty"`
}

// HostCertificate reports whether the app's own hostname is served over HTTPS yet.
func (s *AppDomainService) HostCertificate(ctx context.Context, projectID, appID string) (*HostCertificateView, error) {
	app, err := s.leases.lookupApp(projectID, appID)
	if err != nil {
		return nil, err
	}
	if app.Internal {
		return &HostCertificateView{Status: HostCertificateNone}, nil
	}
	name, err := s.leases.AppServedName(ctx, projectID, appID, app.Name)
	if err != nil {
		return nil, err
	}
	host, err := s.route.Hostname(name, app.ProjectID)
	if err != nil {
		return nil, err
	}
	view := &HostCertificateView{Hostname: host, Status: HostCertificateNone}
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, fmt.Errorf(lookUpNamespaceFormat, err)
	}
	if inst == nil || inst.Namespace == "" {
		return view, nil
	}
	state, err := s.runtime.AppHostCertificate(ctx, inst.Namespace, name)
	switch {
	case errors.Is(err, k8s.ErrNoCertificate):
		return view, nil
	case err != nil:
		return nil, err
	case state.Ready:
		view.Status = apphost.DomainActive
	case state.Failure != "":
		// The app's own hostname is on the platform's domain: the customer has nothing to fix there.
		s.logCause(host, state.Failure)
		view.Status, view.FailureReason = apphost.DomainIssueFailed, certificateOurFault
	case s.overdue(state):
		view.Status, view.FailureReason = apphost.DomainIssueFailed, certificateOurFault
	default:
		view.Status = apphost.DomainIssuing
	}
	return view, nil
}

// Sweep serves each app hostname whose certificate was issued since its last
// deploy, follows each routed domain's certificate, and once a day checks its
// CNAME still names the app; after DomainDetachAfter failures in a row the
// route is taken away.
func (s *AppDomainService) Sweep(ctx context.Context) {
	if err := s.runtime.AttachIssuedAppHostCertificates(ctx); err != nil {
		log.Printf("app hostname certificate sweep: %v", err)
	}
	domains, err := s.domains.ListRoutable()
	if err != nil {
		log.Printf("domain sweep: %v", err)
		return
	}
	for _, domain := range domains {
		domainCtx, cancel := context.WithTimeout(ctx, domainSweepTimeout)
		if err := s.sweepOne(domainCtx, domain); err != nil {
			log.Printf("domain sweep %s: %v", domain.Hostname, err)
		}
		cancel()
	}
}

func (s *AppDomainService) sweepOne(ctx context.Context, domain *apphost.Domain) error {
	release, err := s.leases.holdAppForDeploy(ctx, domain.ProjectID, domain.AppID)
	if err != nil {
		return err
	}
	defer release()
	app, err := s.leases.lookupApp(domain.ProjectID, domain.AppID)
	if err != nil {
		return err
	}
	if app, err = s.asServed(ctx, app); err != nil {
		return err
	}
	inst, err := s.instances.FindByProjectID(domain.ProjectID)
	if err != nil || inst == nil {
		return fmt.Errorf(lookUpNamespaceFormat, errors.Join(err, errNoAppNamespace))
	}
	if domain.LastCheckedAt == nil || s.now().Sub(*domain.LastCheckedAt) >= apphost.DomainRecheckInterval {
		detached, err := s.recheck(ctx, inst.Namespace, app, domain)
		if err != nil || detached {
			return err
		}
	}
	return s.followCertificate(ctx, inst.Namespace, app, domain)
}

func (s *AppDomainService) recheck(ctx context.Context, namespace string, app *apphost.App, domain *apphost.Domain) (bool, error) {
	target, err := s.route.Hostname(app.Name, app.ProjectID)
	if err != nil {
		return false, err
	}
	got, lookupErr := s.dns.CNAME(ctx, domain.Hostname)
	named := namesNoApp
	if lookupErr == nil {
		if named, err = s.cnameNames(ctx, app, got, target); err != nil {
			return false, err // nothing is known against the domain: no failure is counted
		}
	}
	if named == namesThisApp {
		domain.ConsecutiveFailures = 0
		return false, s.domains.SetStatus(domain.ID, domain.Status, domain.FailureReason, 0, s.now())
	}
	reason := fmt.Sprintf("the CNAME of %s points at %q, not %s", domain.Hostname, got, target)
	if named == namesOtherApp {
		reason = addressInUseReason(target)
	}
	if lookupErr != nil {
		log.Printf("custom domain %q: look up the CNAME: %q", domain.Hostname, lookupErr.Error())
		reason = lookupFailedReason(domain.Hostname)
	}
	failures := domain.ConsecutiveFailures + 1
	if failures < apphost.DomainDetachAfter {
		domain.ConsecutiveFailures, domain.FailureReason = failures, reason
		return false, s.domains.SetStatus(domain.ID, domain.Status, reason, failures, s.now())
	}
	if lookupErr != nil {
		reason = lookupDetachedReason(domain.Hostname)
	}
	// The domain may be someone else's now. Released before it is marked: a detached domain is not swept again.
	if err := s.leases.releaseOrigins(ctx, domain.ProjectID, appDomainOwner(domain.AppID, domain.ID)); err != nil {
		return false, err
	}
	if err := s.domains.SetStatus(domain.ID, apphost.DomainDetached, reason, failures, s.now()); err != nil {
		return false, err
	}
	return true, s.SyncApp(ctx, namespace, app)
}

func (s *AppDomainService) followCertificate(ctx context.Context, namespace string, app *apphost.App, domain *apphost.Domain) error {
	state, err := s.runtime.AppDomainCertificate(ctx, namespace, app.Name, domain.Hostname)
	if err != nil {
		return err
	}
	status, reason, cause := apphost.DomainIssuing, "", ""
	switch {
	case state.Ready:
		status = apphost.DomainActive
	case state.AcmeError != "":
		// Before Failure: an invalid order sets both, and Failure's text is cut off before the cause.
		cause = state.AcmeError
		status, reason = apphost.DomainIssueFailed, attemptReason(domain.Hostname, certificateSentence(cause))
		s.retryAttempt(ctx, namespace, state)
	case state.Failure != "":
		cause = state.Failure
		status, reason = apphost.DomainIssueFailed, certificateSentence(cause)
	case s.overdue(state) && (strings.HasPrefix(domain.FailureReason, attemptFailedPrefix) || domain.FailureReason == certificateRejected):
		// A new attempt is running after a failed one: its reason stays until the attempt ends or issues.
		status, reason = apphost.DomainIssueFailed, domain.FailureReason
	case s.overdue(state):
		target, err := s.route.Hostname(app.Name, app.ProjectID)
		if err != nil {
			return err
		}
		status, reason = apphost.DomainIssueFailed, notIssuedReason(domain.Hostname)+"; its CNAME must point at "+target
	}
	if cause != "" {
		s.logCause(domain.Hostname, cause)
	}
	// A CNAME found wrong stays the reason until a later check finds it right.
	if domain.ConsecutiveFailures > 0 {
		reason = domain.FailureReason
	}
	if status == domain.Status && reason == domain.FailureReason {
		return nil
	}
	checked := s.now()
	if domain.LastCheckedAt != nil {
		checked = *domain.LastCheckedAt
	}
	if err := s.domains.SetStatus(domain.ID, status, reason, domain.ConsecutiveFailures, checked); err != nil {
		return err
	}
	if status != apphost.DomainActive {
		return nil
	}
	// The certificate now exists, so the route can serve it.
	return s.SyncApp(ctx, namespace, app)
}

// retryAttempt replaces an ACME attempt that ended in error: cert-manager never retries an errored
// challenge inside its order, so the order stays pending for ever. Deleting the attempt's request
// makes cert-manager start a new order. The request's age is the backoff, so nothing is stored.
// A failure is logged and tried again on the next pass; it never changes what the person is told.
func (s *AppDomainService) retryAttempt(ctx context.Context, namespace string, state k8s.CertificateState) {
	if state.RequestUID == "" || state.RequestCreated.IsZero() || s.now().Sub(state.RequestCreated) < domainRetryEvery {
		return
	}
	if err := s.runtime.RetryCertificateRequest(ctx, namespace, state.RequestName, state.RequestUID); err != nil {
		log.Printf("custom domain: retry the certificate request %s/%s: %v", namespace, state.RequestName, err)
	}
}

func attemptFailedReason(host, cause string) string {
	return fmt.Sprintf("%s%s ended in an error: %s. We start a new attempt once an hour", attemptFailedPrefix, host, cause)
}

// attemptReason says an attempt failed and another follows, except for a name that can never work.
func attemptReason(host, sentence string) string {
	if sentence == certificateRejected {
		return sentence
	}
	return attemptFailedReason(host, sentence)
}

// overdue says a certificate has been unissued for longer than issuing takes.
func (s *AppDomainService) overdue(state k8s.CertificateState) bool {
	return !state.Ready && !state.Since.IsZero() && s.now().Sub(state.Since) >= domainIssueOverdue
}

func notIssuedReason(host string) string {
	return fmt.Sprintf("no certificate yet for %s. The certificate authority must reach it over HTTP on port 80, "+
		"so check its DNS records, any proxy in front of it and any CAA record. We keep trying", host)
}

// StartSweeper runs Sweep while this replica leads. Returns a function that stops it.
func (s *AppDomainService) StartSweeper(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		// A stop and a tick may both be there, and select takes either: only this look keeps a stop from being passed over.
		for ctx.Err() == nil {
			if leading, err := leader.IsLeader(ctx); err == nil && leading {
				s.Sweep(ctx)
			}
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
	}()
	return cancel
}
