package k8s

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ProjectRoleBindingName is the RoleBinding in every project namespace that
// grants provisioning its tenant role there.
const ProjectRoleBindingName = "excalibase-provisioning"

const (
	defaultAccessPoll    = 250 * time.Millisecond
	defaultAccessTimeout = 30 * time.Second
)

var (
	// ErrProjectAccessUnset refuses to create a project namespace provisioning
	// could not then manage.
	ErrProjectAccessUnset = errors.New("project namespace access is not configured: PROJECT_NAMESPACE_ROLE, PROVISIONING_SERVICE_ACCOUNT and POD_NAMESPACE are required")
	// ErrProjectAccessNotInForce: the RoleBinding exists but the API server
	// still refuses provisioning in the namespace.
	ErrProjectAccessNotInForce = errors.New("provisioning's role binding did not take effect in the project namespace")
	// ErrForeignProjectBinding: a binding of that name grants something else.
	ErrForeignProjectBinding = errors.New("the project namespace already holds a different provisioning role binding")
)

// ProjectAccess is the identity provisioning binds, in each project namespace,
// to the tenant ClusterRole it holds nowhere else.
type ProjectAccess struct {
	ClusterRole    string
	ServiceAccount string
	Namespace      string
}

func (a ProjectAccess) validate() error {
	if a.ClusterRole == "" || a.ServiceAccount == "" || a.Namespace == "" {
		return ErrProjectAccessUnset
	}
	return nil
}

// WithProjectAccess returns a copy of the client that binds access in every
// project namespace it creates.
func (c *Client) WithProjectAccess(access ProjectAccess) *Client {
	configured := *c
	configured.projectAccess = access
	return &configured
}

func (a ProjectAccess) binding(namespace string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ProjectRoleBindingName,
			Namespace: namespace,
			Labels:    map[string]string{componentLabelKey: "provisioning-access"},
		},
		RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: a.ClusterRole},
		Subjects: []rbacv1.Subject{{
			Kind: rbacv1.ServiceAccountKind, Name: a.ServiceAccount, Namespace: a.Namespace,
		}},
	}
}

// bindProjectAccess grants provisioning its tenant role in namespace and waits
// until the API server enforces it, since every call after this relies on it.
func (c *Client) bindProjectAccess(ctx context.Context, namespace string) error {
	desired := c.projectAccess.binding(namespace)
	bindings := c.clientset.RbacV1().RoleBindings(namespace)
	_, err := bindings.Create(ctx, desired, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		err = c.checkExistingBinding(ctx, desired)
	}
	if err != nil {
		return fmt.Errorf("bind provisioning in %s: %w", namespace, err)
	}
	return c.waitForProjectAccess(ctx, namespace)
}

// NamespaceDeleting reports whether name is gone or terminating. Reading the
// namespace object is a cluster-wide grant, so it answers after the binding
// in the namespace has been removed.
func (c *Client) NamespaceDeleting(ctx context.Context, name string) (bool, error) {
	ns, err := c.clientset.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("get namespace %s: %w", name, err)
	}
	return ns.DeletionTimestamp != nil, nil
}

func (c *Client) checkExistingBinding(ctx context.Context, desired *rbacv1.RoleBinding) error {
	current, err := c.clientset.RbacV1().RoleBindings(desired.Namespace).Get(ctx, desired.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if current.RoleRef != desired.RoleRef || len(current.Subjects) != 1 || current.Subjects[0] != desired.Subjects[0] {
		return ErrForeignProjectBinding
	}
	return nil
}

func (c *Client) waitForProjectAccess(ctx context.Context, namespace string) error {
	poll, timeout := c.accessPoll, c.accessTimeout
	if poll == 0 {
		poll = defaultAccessPoll
	}
	if timeout == 0 {
		timeout = defaultAccessTimeout
	}
	deadline := time.Now().Add(timeout)
	for {
		allowed, err := c.canManagePolicies(ctx, namespace)
		if err != nil {
			return err
		}
		if allowed {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: %s", ErrProjectAccessNotInForce, namespace)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}

func (c *Client) canManagePolicies(ctx context.Context, namespace string) (bool, error) {
	review := &authorizationv1.SelfSubjectAccessReview{
		Spec: authorizationv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Namespace: namespace, Verb: "create", Group: "networking.k8s.io", Resource: "networkpolicies",
			},
		},
	}
	result, err := c.clientset.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		return false, fmt.Errorf("check provisioning access in %s: %w", namespace, err)
	}
	return result.Status.Allowed, nil
}

// backfillWorkers is how many namespaces are bound at once. Each bind is two or
// three API calls, so a handful of workers clears a large fleet in seconds
// without crowding the API server.
const backfillWorkers = 8

// projectNamespaceSelector picks the namespaces that belong to projects.
const projectNamespaceSelector = "excalibase.io/type=project"

// BackfillReport is what a backfill did, for the boot log.
type BackfillReport struct {
	Bound    int
	Failed   int
	Duration time.Duration
	// FailedNamespaces are the ones to retry.
	FailedNamespaces []string
	// ListFailed is set when the namespaces could not be listed at all, so none was tried:
	// RetryListProjectNamespaces finds them again.
	ListFailed bool
}

// BackfillProjectAccess binds provisioning in every project namespace that has
// no binding yet. Only creating a namespace made one, so namespaces from before
// the tenant role would otherwise stay out of reach after an upgrade. A
// namespace that cannot be bound is reported and the rest are still done.
// Requests into a namespace not yet bound wait for it (see accessGate).
func (c *Client) BackfillProjectAccess(ctx context.Context) (BackfillReport, error) {
	defer c.gate.releaseAll()
	started := time.Now()
	if err := c.projectAccess.validate(); err != nil {
		return BackfillReport{}, err
	}
	names, err := c.listProjectNamespaces(ctx)
	if err != nil {
		return BackfillReport{ListFailed: true}, err
	}
	c.gate.expect(names)
	failures := bindAll(ctx, names, c.backfillBinder().prepareProjectNamespace, c.gate)
	report := BackfillReport{Bound: len(names) - len(failures), Failed: len(failures), Duration: time.Since(started)}
	errs := make([]error, 0, len(failures))
	for _, name := range slices.Sorted(maps.Keys(failures)) {
		report.FailedNamespaces = append(report.FailedNamespaces, name)
		errs = append(errs, failures[name])
	}
	return report, errors.Join(errs...)
}

// errListingProjectNamespaces is what every caller says when the namespace list fails.
func errListingProjectNamespaces(err error) error {
	return fmt.Errorf("list project namespaces: %w", err)
}

// listProjectNamespaces names the project namespaces that are not being deleted.
func (c *Client) listProjectNamespaces(ctx context.Context) ([]string, error) {
	namespaces, err := c.clientset.CoreV1().Namespaces().List(ctx, metav1.ListOptions{LabelSelector: projectNamespaceSelector})
	if err != nil {
		return nil, errListingProjectNamespaces(err)
	}
	var names []string
	for _, ns := range namespaces.Items {
		if ns.DeletionTimestamp == nil {
			names = append(names, ns.Name)
		}
	}
	return names, nil
}

// bindAll binds each namespace on a small worker pool and returns why each failure failed.
func bindAll(ctx context.Context, names []string, bind func(context.Context, string) error, gate *accessGate) map[string]error {
	jobs := make(chan string)
	var (
		mu       sync.Mutex
		failures = map[string]error{}
		wg       sync.WaitGroup
	)
	for range min(backfillWorkers, len(names)) {
		wg.Go(func() {
			for name := range jobs {
				err := bind(ctx, name)
				gate.release(name)
				if err != nil {
					mu.Lock()
					failures[name] = err
					mu.Unlock()
				}
			}
		})
	}
	for _, name := range names {
		jobs <- name
	}
	close(jobs)
	wg.Wait()
	return failures
}

// ArmProjectAccessGate makes requests into project namespaces wait until
// BackfillProjectAccess has bound them. Call it before starting the backfill.
func (c *Client) ArmProjectAccessGate() {
	c.gate.arm()
}

// backfillBinder is the client the backfill binds with: its own, with the larger allowance.
func (c *Client) backfillBinder() *Client {
	if c.backfillClientset == nil {
		return c
	}
	fast := *c
	fast.clientset = c.backfillClientset
	return &fast
}

// Backoff is the wait between rounds of retries: Initial, doubling up to Max.
type Backoff struct {
	Initial, Max time.Duration
	// OnRound, when set, is told after each round that left namespaces unbound which ones
	// and why, so a fault that never clears does not retry in silence. Rounds count from 1.
	OnRound func(round int, failed map[string]error)
}

// nextWait doubles wait, up to ceiling.
func nextWait(wait, ceiling time.Duration) time.Duration {
	if doubled := wait * 2; doubled < ceiling {
		return doubled
	}
	return ceiling
}

// RetryListProjectNamespaces lists the project namespaces, trying again with backoff
// until the list works or ctx ends. It is what a boot whose list failed falls back on.
func (c *Client) RetryListProjectNamespaces(ctx context.Context, backoff Backoff) ([]string, error) {
	wait := backoff.Initial
	for round := 1; ; round++ {
		names, err := c.listProjectNamespaces(ctx)
		if err == nil {
			return names, nil
		}
		if backoff.OnRound != nil {
			backoff.OnRound(round, map[string]error{"(namespace list)": err})
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(ctx.Err(), err)
		case <-time.After(wait):
		}
		wait = nextWait(wait, backoff.Max)
	}
}

// DefaultRetryBackoff is what the boot backfill's retries wait between rounds.
var DefaultRetryBackoff = Backoff{Initial: 5 * time.Second, Max: 2 * time.Minute}

// RetryProjectAccess keeps binding the namespaces the backfill could not, with
// backoff. Until they are bound the storage budget cannot read them, and it
// refuses every reservation, so waiting for the next restart is not an option.
// A namespace that is gone or terminating is dropped, and so is one whose binding
// is foreign, which no retry will fix. It returns the errors of what is still
// unbound when it stops: the foreign bindings, or what the context cut short.
func (c *Client) RetryProjectAccess(ctx context.Context, namespaces []string, backoff Backoff) []error {
	binder := c.backfillBinder()
	pending := slices.Clone(namespaces)
	lastError := map[string]error{}
	var abandoned []error
	wait := backoff.Initial
	for round := 1; len(pending) > 0; round++ {
		var next []string
		for _, name := range pending {
			outcome, err := binder.retryOne(ctx, name)
			switch outcome {
			case retryAgain:
				next = append(next, name)
				lastError[name] = err
			case retryAbandon:
				abandoned = append(abandoned, err)
			}
		}
		pending = next
		if len(pending) == 0 {
			break
		}
		if backoff.OnRound != nil {
			backoff.OnRound(round, still(pending, lastError))
		}
		select {
		case <-ctx.Done():
			for _, name := range pending {
				abandoned = append(abandoned, errors.Join(ctx.Err(), lastError[name]))
			}
			return abandoned
		case <-time.After(wait):
		}
		wait = nextWait(wait, backoff.Max)
	}
	return abandoned
}

// stillBindable reads the namespace afresh: one that is gone, terminating or no longer a
// project's is not bound, whatever the caller's list said.
func (c *Client) stillBindable(ctx context.Context, name string) (bool, error) {
	ns, err := c.clientset.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get namespace %s: %w", name, err)
	}
	return ns.DeletionTimestamp == nil && ns.Labels["excalibase.io/type"] == "project", nil
}

// still is the last error of each namespace in pending.
func still(pending []string, lastError map[string]error) map[string]error {
	failed := make(map[string]error, len(pending))
	for _, name := range pending {
		failed[name] = lastError[name]
	}
	return failed
}

type retryOutcome int

const (
	retryDone retryOutcome = iota
	retryAgain
	retryAbandon
)

func (c *Client) retryOne(ctx context.Context, namespace string) (retryOutcome, error) {
	bindable, err := c.stillBindable(ctx, namespace)
	if err != nil {
		return retryAgain, err
	}
	if !bindable {
		return retryDone, nil
	}
	switch err := c.prepareProjectNamespace(ctx, namespace); {
	case err == nil:
		return retryDone, nil
	case errors.Is(err, ErrForeignProjectBinding):
		return retryAbandon, err
	default:
		return retryAgain, err
	}
}
