package k8s

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

// A canary (EXC-919) is the idle slot running the new version beside the live one, both selected by the app's
// Service, so traffic splits by ready copies. Its state lives on the Service, never in memory: canary-slot names
// the slot, canary-phase says whether it is still starting (selected by nothing) or live (selected with the
// live slot), and canary-since is when it began. The canary's Deployment carries canary-until, its hold limit.
const (
	canarySlotAnnotation  = "excalibase.io/canary-slot"
	canaryPhaseAnnotation = "excalibase.io/canary-phase"
	canarySinceAnnotation = "excalibase.io/canary-since"
	canaryUntilAnnotation = "excalibase.io/canary-until"

	CanaryStarting = "starting"
	CanaryLive     = "live"

	// canaryUnreadyLimit is how long a live canary may have no ready copy before it counts as unhealthy.
	canaryUnreadyLimit = time.Minute
)

// ErrCanaryRunning: the app already runs a canary, which must be promoted or aborted first.
var ErrCanaryRunning = errors.New("the app already runs a canary: promote or abort it first")

// CanaryInfo is one app's canary as its Service and Deployment record it, for the sweep that ends it.
type CanaryInfo struct {
	AppID, AppName string
	Slot           AppSlot
	Phase          string
	DeployID       string
	Since, Until   time.Time
	// Problem is why the canary's copies are unhealthy, empty while they are fine.
	Problem string
}

// canaryOf reads the canary the Service records: none, or a slot that is not the live one in a known phase.
// Anything else is an error, never a guess.
func canaryOf(service *corev1.Service, live AppSlot) (AppSlot, string, error) {
	raw, ok := service.Annotations[canarySlotAnnotation]
	if !ok || raw == "" {
		return "", "", nil
	}
	slot := AppSlot(raw)
	phase := service.Annotations[canaryPhaseAnnotation]
	if !validSlot(slot) || slot == live {
		return "", "", fmt.Errorf("the app's service names %q as its canary, which is no idle slot", raw)
	}
	if phase != CanaryStarting && phase != CanaryLive {
		return "", "", fmt.Errorf("the app's service names an unknown canary phase %q", phase)
	}
	return slot, phase, nil
}

// selectServing is the one writer of the Service's selector: the live slot alone, or both slots while a canary
// is live (the app's labels without the slot). Every apply, restore, flip and canary step goes through it.
func selectServing(service *corev1.Service) error {
	live, err := parseLiveSlot(service.Annotations[liveSlotAnnotation])
	if err != nil {
		return err
	}
	_, phase, err := canaryOf(service, live)
	if err != nil {
		return err
	}
	base := maps.Clone(service.Spec.Selector)
	if base == nil {
		base = map[string]string{}
	}
	delete(base, slotLabel)
	if phase == CanaryLive {
		service.Spec.Selector = base
		return nil
	}
	service.Spec.Selector = withSlotLabel(base, live)
	return nil
}

func clearCanary(service *corev1.Service) {
	delete(service.Annotations, canarySlotAnnotation)
	delete(service.Annotations, canaryPhaseAnnotation)
	delete(service.Annotations, canarySinceAnnotation)
}

// appService reads the app's Service, refused when it is not the app's.
func (c *Client) appService(ctx context.Context, namespace, appName, appID string) (*corev1.Service, error) {
	service, err := c.clientset.CoreV1().Services(namespace).Get(ctx, AppServiceName(appName), metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf(errReadAppService, err)
	}
	if service.Labels[AppLabelApp] != appID {
		return nil, fmt.Errorf("service %s/%s belongs to something other than this app", namespace, service.Name)
	}
	return service, nil
}

// updateAppService changes the app's Service from a fresh read, again on a conflict, and only if it is the app's.
func (c *Client) updateAppService(ctx context.Context, namespace, appName, appID string, change func(*corev1.Service) error) error {
	services := c.clientset.CoreV1().Services(namespace)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		service, err := c.appService(ctx, namespace, appName, appID)
		if err != nil {
			return err
		}
		if service.Annotations == nil {
			service.Annotations = map[string]string{}
		}
		if err := change(service); err != nil {
			return err
		}
		_, err = services.Update(ctx, service, metav1.UpdateOptions{})
		return err
	})
}

// BeginCanary records that slot is starting as the app's canary, before its copies are written, so nothing can
// take the slot for a standby meanwhile. The selector does not change: a starting canary gets no traffic.
func (c *Client) BeginCanary(ctx context.Context, namespace, appName, appID string, slot AppSlot) error {
	return c.updateAppService(ctx, namespace, appName, appID, func(service *corev1.Service) error {
		live, err := parseLiveSlot(service.Annotations[liveSlotAnnotation])
		if err != nil {
			return err
		}
		if !validSlot(slot) || slot == live {
			return fmt.Errorf("begin canary: %q is not the idle slot", slot)
		}
		if current, _, err := canaryOf(service, live); err != nil || current != "" {
			return errors.Join(ErrCanaryRunning, err)
		}
		service.Annotations[liveSlotAnnotation] = string(live)
		service.Annotations[canarySlotAnnotation] = string(slot)
		service.Annotations[canaryPhaseAnnotation] = CanaryStarting
		service.Annotations[canarySinceAnnotation] = time.Now().UTC().Format(time.RFC3339)
		return selectServing(service)
	})
}

// OpenCanary sends the starting canary its share: once its Deployment runs deployID with every copy ready, the
// Deployment gets its hold limit (and loses any standby time, which would stop it), then one Service update
// marks the canary live and selects both slots.
func (c *Client) OpenCanary(ctx context.Context, namespace, appName, appID, deployID string, slot AppSlot, until time.Time) error {
	if err := c.requireCanary(ctx, namespace, appName, appID, slot, CanaryStarting); err != nil {
		return err
	}
	name := AppSlotDeploymentName(appName, slot)
	err := c.updateAppDeployment(ctx, namespace, name, func(dep *appsv1.Deployment) error {
		if err := canaryDeployment(dep, appID, deployID); err != nil {
			return err
		}
		if !converged(dep) {
			return fmt.Errorf("%w: %s has copies that are not ready to take traffic", ErrAppRollout, name)
		}
		dep.Annotations[canaryUntilAnnotation] = until.UTC().Format(time.RFC3339)
		delete(dep.Annotations, standbyUntilAnnotation)
		return nil
	})
	if err != nil {
		return err
	}
	return c.updateAppService(ctx, namespace, appName, appID, func(service *corev1.Service) error {
		if err := expectCanary(service, slot, CanaryStarting); err != nil {
			return err
		}
		service.Annotations[canaryPhaseAnnotation] = CanaryLive
		return selectServing(service)
	})
}

// canaryDeployment refuses a Deployment that is not the app's, runs no copies or runs another deploy.
func canaryDeployment(dep *appsv1.Deployment, appID, deployID string) error {
	if !ownsApp(dep.Labels, appID) {
		return fmt.Errorf(errSlotForeignOwner, ErrAppRollout, dep.Name)
	}
	if deployID == "" || dep.Annotations[appDeployAnnotation] != deployID {
		return fmt.Errorf("%w: %s runs another version than the canary", ErrAppRollout, dep.Name)
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas == 0 {
		return fmt.Errorf("%w: %s runs no copies", ErrAppRollout, dep.Name)
	}
	if dep.Annotations == nil {
		dep.Annotations = map[string]string{}
	}
	return nil
}

func (c *Client) requireCanary(ctx context.Context, namespace, appName, appID string, slot AppSlot, phase string) error {
	service, err := c.appService(ctx, namespace, appName, appID)
	if err != nil {
		return err
	}
	return expectCanary(service, slot, phase)
}

func expectCanary(service *corev1.Service, slot AppSlot, phase string) error {
	live, err := parseLiveSlot(service.Annotations[liveSlotAnnotation])
	if err != nil {
		return err
	}
	current, currentPhase, err := canaryOf(service, live)
	if err != nil {
		return err
	}
	if current != slot || currentPhase != phase {
		return fmt.Errorf("%w: the %s slot is not a %s canary", ErrAppRollout, slot, phase)
	}
	return nil
}

// CloseCanary sends all traffic back to the live slot and forgets the canary. The canary's copies stay until the
// caller discards them, so no request is routed to a copy that is going away. An app with no canary is left alone.
func (c *Client) CloseCanary(ctx context.Context, namespace, appName, appID string) error {
	service, err := c.appService(ctx, namespace, appName, appID)
	if err != nil {
		return err
	}
	if slot := AppSlot(service.Annotations[canarySlotAnnotation]); validSlot(slot) {
		// The hold comes off first, so a Service recreated later never routes to a canary that was closed.
		if err := c.dropCanaryHold(ctx, namespace, AppSlotDeploymentName(appName, slot), appID); err != nil {
			return err
		}
	}
	err = c.updateAppService(ctx, namespace, appName, appID, func(service *corev1.Service) error {
		if _, has := service.Annotations[canarySlotAnnotation]; !has {
			return errNothingToClose
		}
		clearCanary(service)
		return selectServing(service)
	})
	if errors.Is(err, errNothingToClose) {
		return nil
	}
	return err
}

var errNothingToClose = errors.New("no canary")

func (c *Client) dropCanaryHold(ctx context.Context, namespace, name, appID string) error {
	err := c.updateAppDeployment(ctx, namespace, name, func(dep *appsv1.Deployment) error {
		if !ownsApp(dep.Labels, appID) {
			return fmt.Errorf(errSlotForeignOwner, ErrAppRollout, dep.Name)
		}
		delete(dep.Annotations, canaryUntilAnnotation)
		return nil
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// CanaryScale is a canary's new count of copies: the deploy and slot it must be, and its version as rendered,
// which a runtime that makes each copy itself (a single host) needs to make more.
type CanaryScale struct {
	DeployID string
	Slot     AppSlot
	Replicas int32
	Workload *AppWorkload
}

// ScaleCanary sets how many copies the live canary runs, a promote's first step: traffic stays split while the
// copies come up, so the flip that follows moves it to a slot already sized to serve it all. The Deployment already
// holds the canary's version, so only its count changes here.
func (c *Client) ScaleCanary(ctx context.Context, namespace, appName, appID string, scale CanaryScale) error {
	deployID, slot, replicas := scale.DeployID, scale.Slot, scale.Replicas
	if replicas < 1 {
		return errors.New("scale canary: a canary runs at least one copy")
	}
	if err := c.requireCanary(ctx, namespace, appName, appID, slot, CanaryLive); err != nil {
		return err
	}
	return c.updateAppDeployment(ctx, namespace, AppSlotDeploymentName(appName, slot), func(dep *appsv1.Deployment) error {
		if err := canaryDeployment(dep, appID, deployID); err != nil {
			return err
		}
		dep.Spec.Replicas = &replicas
		return nil
	})
}

// Canaries lists the namespace's canaries with what the sweep needs: the hold limit, and why the copies are
// unhealthy, judged at now.
func (c *Client) Canaries(ctx context.Context, namespace string, now time.Time) ([]CanaryInfo, error) {
	services, err := c.clientset.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/managed-by=" + appManagedByValue})
	if err != nil {
		return nil, fmt.Errorf("list the app services: %w", err)
	}
	var out []CanaryInfo
	var failures []error
	for i := range services.Items {
		service := &services.Items[i]
		if service.Annotations[canarySlotAnnotation] == "" {
			continue
		}
		info, err := c.canaryInfo(ctx, namespace, service, now)
		if err != nil {
			failures = append(failures, fmt.Errorf("service %s: %w", service.Name, err))
			continue
		}
		out = append(out, info)
	}
	return out, errors.Join(failures...)
}

func (c *Client) canaryInfo(ctx context.Context, namespace string, service *corev1.Service, now time.Time) (CanaryInfo, error) {
	live, err := parseLiveSlot(service.Annotations[liveSlotAnnotation])
	if err != nil {
		return CanaryInfo{}, err
	}
	slot, phase, err := canaryOf(service, live)
	if err != nil {
		return CanaryInfo{}, err
	}
	info := CanaryInfo{AppID: service.Labels[AppLabelApp], AppName: service.Labels[AppLabelName], Slot: slot, Phase: phase}
	info.Since, _ = time.Parse(time.RFC3339, service.Annotations[canarySinceAnnotation])
	dep, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, AppSlotDeploymentName(info.AppName, slot), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		info.Problem = "the canary's copies are gone"
		return info, nil
	}
	if err != nil {
		return CanaryInfo{}, fmt.Errorf(errReadAppDeployment, err)
	}
	info.DeployID = dep.Annotations[appDeployAnnotation]
	info.Until, _ = time.Parse(time.RFC3339, dep.Annotations[canaryUntilAnnotation])
	if phase == CanaryLive {
		info.Problem = c.canaryProblem(ctx, namespace, dep, now)
	}
	return info, nil
}

// canaryProblem is why a live canary's copies are unhealthy: a pod the deploy check would fail on, or no copy
// available for longer than canaryUnreadyLimit, read from the Deployment's condition so no memory is needed.
func (c *Client) canaryProblem(ctx context.Context, namespace string, dep *appsv1.Deployment, now time.Time) string {
	if reason, message, bad := c.badPod(ctx, namespace, dep); bad {
		return reason + ": " + message
	}
	if dep.Status.AvailableReplicas > 0 {
		return ""
	}
	for _, condition := range dep.Status.Conditions {
		if condition.Type == appsv1.DeploymentAvailable && condition.Status != corev1.ConditionTrue &&
			now.Sub(condition.LastTransitionTime.Time) > canaryUnreadyLimit {
			return "no copy of the canary has been ready for over a minute"
		}
	}
	return ""
}

// canarySlotOfApp is the slot the app's Service names as its canary, starting or live; "" for none.
func (c *Client) canarySlotOfApp(ctx context.Context, namespace, appID string) (AppSlot, error) {
	services, err := c.clientset.CoreV1().Services(namespace).List(ctx, metav1.ListOptions{LabelSelector: appOwnedSelector(appID)})
	if err != nil {
		return "", fmt.Errorf("list the app's service: %w", err)
	}
	for i := range services.Items {
		service := &services.Items[i]
		live, err := parseLiveSlot(service.Annotations[liveSlotAnnotation])
		if err != nil {
			return "", err
		}
		if slot, _, err := canaryOf(service, live); err != nil || slot != "" {
			return slot, err
		}
	}
	return "", nil
}
