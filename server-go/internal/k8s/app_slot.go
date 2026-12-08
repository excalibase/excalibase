package k8s

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// AppSlot is one of the two Deployments an app can run (EXC-918): blue is the
// Deployment every app has always had, green is the one a blue-green switch
// uses while the other serves.
type AppSlot string

const (
	SlotBlue  AppSlot = "blue"
	SlotGreen AppSlot = "green"

	// appGreenObjectPrefix is not appObjectPrefix on purpose: an app named
	// "web-green" owns "app-web-green", so green of "web" must never be that name.
	appGreenObjectPrefix = "appg-"
	// liveSlotAnnotation, on the app's Service, names the slot that serves. A Service
	// without it belongs to an app that was never switched, which serves from blue.
	liveSlotAnnotation   = "excalibase.io/live-slot"
	errSlotForeignOwner  = "%w: %s belongs to something other than this app"
	errReadAppDeployment = "read app deployment: %w"
	errReadAppService    = "read the app's service: %w"
)

// validSlot is true for the two slots; anything else must never reach a name or a delete.
func validSlot(slot AppSlot) bool { return slot == SlotBlue || slot == SlotGreen }

// AppSlotDeploymentName is the name of the Deployment that holds slot for the app.
func AppSlotDeploymentName(appName string, slot AppSlot) string {
	if slot == SlotGreen {
		return appGreenObjectPrefix + appName
	}
	return AppObjectName(appName)
}

// liveSlot reads which slot serves. Nothing recorded is blue; a value that is
// not a slot fails, since guessing could point a resume at the standby.
func (c *Client) liveSlot(ctx context.Context, namespace, appName, appID string) (AppSlot, error) {
	live, _, _, err := c.slotRecord(ctx, namespace, appName, appID)
	return live, err
}

// slotRecord reads the live slot and the canary, if any, from the app's Service.
func (c *Client) slotRecord(ctx context.Context, namespace, appName, appID string) (live, canary AppSlot, phase string, err error) {
	service, err := c.appService(ctx, namespace, appName, appID)
	if apierrors.IsNotFound(err) {
		return SlotBlue, "", "", nil
	}
	if err != nil {
		return "", "", "", err
	}
	if live, err = parseLiveSlot(service.Annotations[liveSlotAnnotation]); err != nil {
		return "", "", "", err
	}
	canary, phase, err = canaryOf(service, live)
	return live, canary, phase, err
}

// protectedSlot is true for the Deployment that serves the app or runs as its canary: no standby time stops it.
func (c *Client) protectedSlot(ctx context.Context, namespace string, dep *appsv1.Deployment) (bool, error) {
	appName := dep.Labels[AppLabelName]
	live, canary, _, err := c.slotRecord(ctx, namespace, appName, dep.Labels[AppLabelApp])
	if err != nil {
		return false, fmt.Errorf("deployment %s: %w", dep.Name, err)
	}
	return dep.Name == AppSlotDeploymentName(appName, live) || (canary != "" && dep.Name == AppSlotDeploymentName(appName, canary)), nil
}

// parseLiveSlot reads a recorded live slot: nothing recorded is blue, a value that is no slot fails.
func parseLiveSlot(recorded string) (AppSlot, error) {
	switch slot := AppSlot(recorded); slot {
	case "", SlotBlue:
		return SlotBlue, nil
	case SlotGreen:
		return SlotGreen, nil
	default:
		return "", fmt.Errorf("the app's service names an unknown live slot %q", slot)
	}
}

// ownsApp is true for an object this platform made for the app.
func ownsApp(labels map[string]string, appID string) bool {
	return labels["app.kubernetes.io/managed-by"] == appManagedByValue && appID != "" && labels[AppLabelApp] == appID
}

// liveDeploymentName is the name of the Deployment that serves the app now.
func (c *Client) liveDeploymentName(ctx context.Context, namespace, appName, appID string) (string, error) {
	slot, err := c.liveSlot(ctx, namespace, appName, appID)
	if err != nil {
		return "", err
	}
	return AppSlotDeploymentName(appName, slot), nil
}

// slotDeploymentNames are the names an app's Deployments may hold, live slot first.
func (c *Client) slotDeploymentNames(ctx context.Context, namespace, appName, appID string) ([]string, error) {
	live, err := c.liveDeploymentName(ctx, namespace, appName, appID)
	if err != nil {
		return nil, err
	}
	names := []string{live}
	for _, slot := range []AppSlot{SlotBlue, SlotGreen} {
		if name := AppSlotDeploymentName(appName, slot); name != live {
			names = append(names, name)
		}
	}
	return names, nil
}

const (
	// slotLabel is on every app pod; a switched app's Service selects by it.
	slotLabel = "excalibase.io/slot"
	// standbyUntilAnnotation, on the slot that no longer serves, is when its copies may stop (RFC 3339).
	standbyUntilAnnotation = "excalibase.io/standby-until"
)

// withSlotLabel copies labels and sets the slot.
func withSlotLabel(labels map[string]string, slot AppSlot) map[string]string {
	out := make(map[string]string, len(labels)+1)
	maps.Copy(out, labels)
	out[slotLabel] = string(slot)
	return out
}

func otherSlot(slot AppSlot) AppSlot {
	if slot == SlotGreen {
		return SlotBlue
	}
	return SlotGreen
}

// IntoSlot is the workload as the given slot runs it: its own Deployment, env and pull Secrets (so a
// standby always restarts with its own version's values) and pods labelled by slot. Green's selector
// carries the slot too; blue's cannot, a Deployment's selector being immutable. The workload it is
// called on is not changed. An app with a disk has one writer and cannot run in two slots.
func (w *AppWorkload) IntoSlot(slot AppSlot) (*AppWorkload, error) {
	if w.Disk != nil {
		return nil, fmt.Errorf("%w: an app with a disk cannot run in two slots", ErrRenderApp)
	}
	out := *w
	out.Deployment = w.Deployment.DeepCopy()
	appName := out.Deployment.Labels[AppLabelName]
	out.Deployment.Spec.Template.Labels = withSlotLabel(out.Deployment.Spec.Template.Labels, slot)
	if slot == SlotBlue {
		return &out, nil
	}
	name := AppSlotDeploymentName(appName, slot)
	out.Deployment.Name = name
	out.Deployment.Spec.Selector = &metav1.LabelSelector{MatchLabels: withSlotLabel(out.Deployment.Spec.Selector.MatchLabels, slot)}
	pod := &out.Deployment.Spec.Template.Spec
	if w.EnvSecret != nil {
		out.EnvSecret = w.EnvSecret.DeepCopy()
		out.EnvSecret.Name = name + appEnvSecretSuffix
		for i := range pod.Containers {
			renameSecretRefs(pod.Containers[i].Env, w.EnvSecret.Name, out.EnvSecret.Name)
		}
	}
	if w.PullSecret != nil {
		out.PullSecret = w.PullSecret.DeepCopy()
		out.PullSecret.Name = name + appPullSecretSuffix
		for i := range pod.ImagePullSecrets {
			if pod.ImagePullSecrets[i].Name == w.PullSecret.Name {
				pod.ImagePullSecrets[i].Name = out.PullSecret.Name
			}
		}
	}
	return &out, nil
}

func renameSecretRefs(env []corev1.EnvVar, from, to string) {
	for i := range env {
		if ref := env[i].ValueFrom; ref != nil && ref.SecretKeyRef != nil && ref.SecretKeyRef.Name == from {
			ref.SecretKeyRef.Name = to
		}
	}
}

// AdoptBlueSlot brings an app made before slots into the two-slot model: its pods get the slot label
// (a rolling update that never drops below the asked-for count) and its Service records blue as live
// and selects it. An app already adopted is left alone.
func (c *Client) AdoptBlueSlot(ctx context.Context, namespace string, app *apphost.App, timeout time.Duration) error {
	name := AppObjectName(app.Name)
	err := c.updateAppDeployment(ctx, namespace, name, func(dep *appsv1.Deployment) error {
		if !ownsApp(dep.Labels, app.ID) {
			return fmt.Errorf("deployment %s/%s belongs to something other than this app; refusing to adopt it", namespace, name)
		}
		if dep.Spec.Template.Labels[slotLabel] == string(SlotBlue) {
			return errAlreadySlotted
		}
		dep.Spec.Template.Labels = withSlotLabel(dep.Spec.Template.Labels, SlotBlue)
		return nil
	})
	if err != nil && !errors.Is(err, errAlreadySlotted) {
		return err
	}
	// Always wait: a retry after a timeout finds the pods already labelled and must not skip the wait.
	if err := c.waitForApp(ctx, namespace, name, "", timeout); err != nil {
		return err
	}
	return c.recordLiveSlot(ctx, namespace, app, SlotBlue)
}

var errAlreadySlotted = errors.New("already slotted")

// recordLiveSlot writes the live slot onto the app's Service when it records none yet. A Service that
// already records a slot is left as it is; one that is not this app's is refused.
func (c *Client) recordLiveSlot(ctx context.Context, namespace string, app *apphost.App, slot AppSlot) error {
	services := c.clientset.CoreV1().Services(namespace)
	service, err := services.Get(ctx, AppServiceName(app.Name), metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf(errReadAppService, err)
	}
	if !ownsApp(service.Labels, app.ID) {
		return fmt.Errorf("service %s/%s belongs to something other than this app; refusing to record its live slot", namespace, service.Name)
	}
	if service.Annotations[liveSlotAnnotation] != "" {
		return nil
	}
	if err := setLiveSlot(service, slot); err != nil {
		return err
	}
	if _, err := services.Update(ctx, service, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("record the app's live slot: %w", err)
	}
	return nil
}

// setLiveSlot is the one writer of the live-slot record and the selector that matches it.
func setLiveSlot(service *corev1.Service, slot AppSlot) error {
	if !validSlot(slot) {
		return fmt.Errorf("%q is not a slot", slot)
	}
	if service.Annotations == nil {
		service.Annotations = map[string]string{}
	}
	service.Annotations[liveSlotAnnotation] = string(slot)
	return selectServing(service)
}

// ApplyAppSlot runs the workload in its slot beside the one serving. It writes the slot's Deployment
// and Secrets and nothing shared: the Service, the policies and the route move only at the flip.
func (c *Client) ApplyAppSlot(ctx context.Context, namespace string, workload *AppWorkload) error {
	if workload == nil || workload.Deployment == nil || workload.Disk != nil {
		return fmt.Errorf("apply app slot: nothing rendered for a slot")
	}
	if err := c.requireDeploymentOwner(ctx, namespace, workload.Deployment); err != nil {
		return err
	}
	return c.applyDeploymentWithSecrets(ctx, namespace, workload)
}

// FlipAppSlot sends the app's traffic to the slot: the policies and the Service ports of the version
// now serving, the selector and the live-slot record in one Service update, then the route. The slot
// that stopped serving is marked to stay warm until standbyUntil; the slot that serves from now on loses
// the standby time it may carry from an earlier switch, before the Service moves, so the sweep (which
// takes no lease) cannot stop it. The slot must be the one the workload runs in and have all its copies ready.
func (c *Client) FlipAppSlot(ctx context.Context, namespace string, workload *AppWorkload, to AppSlot, standbyUntil time.Time) error {
	if workload == nil || workload.Deployment == nil || workload.Service == nil {
		return fmt.Errorf("flip app slot: nothing rendered")
	}
	if to != SlotBlue && to != SlotGreen {
		return fmt.Errorf("flip app slot: %q is not a slot", to)
	}
	appName := workload.Deployment.Labels[AppLabelName]
	if workload.Deployment.Name != AppSlotDeploymentName(appName, to) {
		return fmt.Errorf("flip app slot: the workload is not the one the %s slot runs", to)
	}
	target := AppSlotDeploymentName(appName, to)
	standbyBefore, err := c.clearStandbyOfReadySlot(ctx, namespace, target, workload.Deployment)
	if err != nil {
		return err
	}
	if err := c.requireOutgoingSlotOwned(ctx, namespace, AppSlotDeploymentName(appName, otherSlot(to)), workload.Deployment.Labels[AppLabelApp]); err != nil {
		c.restoreStandby(ctx, namespace, target, standbyBefore)
		return err
	}
	moved, routeErr := c.moveAppTraffic(ctx, namespace, workload, to)
	if routeErr != nil && !moved {
		c.restoreStandby(ctx, namespace, target, standbyBefore)
		return routeErr
	}
	// The Service points at the target from here on: it must carry no stop time, whatever the sweep wrote
	// between the strip above and the move.
	c.clearStandby(ctx, namespace, target)
	markErr := c.markOutgoingSlot(ctx, namespace, workload, to, standbyUntil)
	if routeErr != nil {
		return routeNotWritten(errors.Join(routeErr, markErr))
	}
	return markErr
}

// markOutgoingSlot gives the slot that stopped serving the time its copies may stop.
func (c *Client) markOutgoingSlot(ctx context.Context, namespace string, workload *AppWorkload, to AppSlot, standbyUntil time.Time) error {
	appName := workload.Deployment.Labels[AppLabelName]
	err := c.updateAppDeployment(ctx, namespace, AppSlotDeploymentName(appName, otherSlot(to)), func(dep *appsv1.Deployment) error {
		if !ownsApp(dep.Labels, workload.Deployment.Labels[AppLabelApp]) {
			return fmt.Errorf(errSlotForeignOwner, ErrAppRollout, dep.Name)
		}
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		dep.Annotations[standbyUntilAnnotation] = standbyUntil.UTC().Format(time.RFC3339)
		return nil
	})
	if errors.Is(err, ErrAppNotDeployed) {
		return nil
	}
	return err
}

// StopSlot stops the copies of the slot that does not serve at once, keeping its spec: a switch that keeps
// no warm copies ends the old version here instead of waiting for the sweep.
func (c *Client) StopSlot(ctx context.Context, namespace, appName, appID string, slot AppSlot) error {
	if !validSlot(slot) {
		return fmt.Errorf("stop slot: %q is not a slot", slot)
	}
	return c.updateAppDeployment(ctx, namespace, AppSlotDeploymentName(appName, slot), func(dep *appsv1.Deployment) error {
		if !ownsApp(dep.Labels, appID) {
			return fmt.Errorf(errSlotForeignOwner, ErrAppRollout, dep.Name)
		}
		live, err := c.liveDeploymentName(ctx, namespace, appName, appID)
		if err != nil {
			return err
		}
		if dep.Name == live {
			return fmt.Errorf("the %s slot serves the app and cannot be stopped", slot)
		}
		zero := int32(0)
		dep.Spec.Replicas = &zero
		delete(dep.Annotations, standbyUntilAnnotation)
		return nil
	})
}

// clearStandby removes a slot's stop time, and the hold of a canary it was promoted from; a failure is logged,
// since the next sweep re-checks the slot.
func (c *Client) clearStandby(ctx context.Context, namespace, name string) {
	err := c.updateAppDeployment(ctx, namespace, name, func(dep *appsv1.Deployment) error {
		delete(dep.Annotations, standbyUntilAnnotation)
		delete(dep.Annotations, canaryUntilAnnotation)
		return nil
	})
	if err != nil {
		log.Printf("flip %s/%s: clear the stop time of the slot that serves: %v", namespace, name, err)
	}
}

// requireOutgoingSlotOwned refuses a flip whose other slot's Deployment is another app's, before traffic moves.
func (c *Client) requireOutgoingSlotOwned(ctx context.Context, namespace, name, appID string) error {
	dep, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf(errReadAppDeployment, err)
	}
	if !ownsApp(dep.Labels, appID) {
		return fmt.Errorf(errSlotForeignOwner, ErrAppRollout, name)
	}
	return nil
}

// slotTimes are the annotations that limit how long a slot runs: a standby's stop time and a canary's hold.
var slotTimes = []string{standbyUntilAnnotation, canaryUntilAnnotation}

// clearStandbyOfReadySlot refuses a slot whose copies are not all ready and removes its standby time and its canary
// hold, returning what they were.
func (c *Client) clearStandbyOfReadySlot(ctx context.Context, namespace, name string, want *appsv1.Deployment) (map[string]string, error) {
	var before map[string]string
	err := c.updateAppDeployment(ctx, namespace, name, func(dep *appsv1.Deployment) error {
		if !ownsApp(dep.Labels, want.Labels[AppLabelApp]) {
			return fmt.Errorf(errSlotForeignOwner, ErrAppRollout, name)
		}
		if dep.Annotations[appDeployAnnotation] != want.Annotations[appDeployAnnotation] {
			return fmt.Errorf("%w: %s runs another version than the one to send traffic to", ErrAppRollout, name)
		}
		if dep.Spec.Replicas == nil || *dep.Spec.Replicas == 0 || !converged(dep) {
			return fmt.Errorf("%w: %s has no ready copies to send traffic to", ErrAppRollout, name)
		}
		before = map[string]string{}
		for _, key := range slotTimes {
			if value, has := dep.Annotations[key]; has {
				before[key] = value
				delete(dep.Annotations, key)
			}
		}
		return nil
	})
	return before, err
}

func (c *Client) restoreStandby(ctx context.Context, namespace, name string, times map[string]string) {
	if len(times) == 0 {
		return
	}
	err := c.updateAppDeployment(ctx, namespace, name, func(dep *appsv1.Deployment) error {
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		maps.Copy(dep.Annotations, times)
		return nil
	})
	if err != nil {
		log.Printf("flip %s/%s: put back the standby time: %v", namespace, name, err)
	}
}

// moveAppTraffic writes the shared objects of the version that serves from now on.
// moved is true once the Service points at the new slot: from then on a failure of the route is not a
// failed flip, and the target must not be given a stop time again.
func (c *Client) moveAppTraffic(ctx context.Context, namespace string, workload *AppWorkload, to AppSlot) (moved bool, err error) {
	if err := c.applyAppPolicies(ctx, namespace, workload); err != nil {
		return false, err
	}
	service := workload.Service.DeepCopy()
	if service.Annotations == nil {
		service.Annotations = map[string]string{}
	}
	service.Annotations[liveSlotAnnotation] = string(to)
	if err := c.applyAppService(ctx, namespace, service); err != nil {
		return false, err
	}
	return true, c.applyAppRoute(ctx, namespace, workload)
}

// routeNotWritten wraps what went wrong with the route after the Service moved.
func routeNotWritten(cause error) error {
	return errors.Join(ErrTrafficMovedRouteNotWritten, cause)
}

// ErrTrafficMovedRouteNotWritten says the Service now sends traffic to the new slot but the route (Ingress
// and certificate) is still the old version's. The flip happened; the caller must write the route again.
var ErrTrafficMovedRouteNotWritten = errors.New("traffic moved to the new slot but its route was not written")

// RetireExpiredStandbys stops the copies of every standby slot in the namespace whose time has passed
// and returns how many it stopped. It keeps the slot's spec, so it is a stop, not a delete. A slot that
// serves is never touched, whatever its annotation says.
func (c *Client) RetireExpiredStandbys(ctx context.Context, namespace string, now time.Time) (int, error) {
	list, err := c.clientset.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{LabelSelector: "excalibase.io/component=" + appComponentLabel})
	if err != nil {
		return 0, fmt.Errorf("list the standby slots: %w", err)
	}
	retired := 0
	var failures []error
	for i := range list.Items {
		stopped, err := c.retireIfExpired(ctx, namespace, &list.Items[i], now)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if stopped {
			retired++
		}
	}
	return retired, errors.Join(failures...)
}

// retireIfExpired stops one slot whose standby time has passed, unless it serves. A failure is the
// slot's own: the sweep goes on to the others.
func (c *Client) retireIfExpired(ctx context.Context, namespace string, dep *appsv1.Deployment, now time.Time) (bool, error) {
	raw, standby := dep.Annotations[standbyUntilAnnotation]
	if !standby {
		return false, nil
	}
	until, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false, fmt.Errorf("deployment %s: unreadable standby time %q", dep.Name, raw)
	}
	if now.Before(until) {
		return false, nil
	}
	if protected, err := c.protectedSlot(ctx, namespace, dep); err != nil || protected {
		return false, err
	}
	stop := c.stopExpiredStandby(ctx, namespace, now)
	stopped := false
	err = c.updateAppDeployment(ctx, namespace, dep.Name, func(fresh *appsv1.Deployment) error {
		before := fresh.Spec.Replicas
		if err := stop(fresh); err != nil {
			return err
		}
		stopped = fresh.Spec.Replicas != before
		return nil
	})
	return stopped && err == nil, err
}

// stopExpiredStandby stops the copies only if, on the copy it is handed, the standby time is still there
// and has passed: the sweep takes no lease, so a switch-back or a new version may have cleared it since.
func (c *Client) stopExpiredStandby(ctx context.Context, namespace string, now time.Time) func(*appsv1.Deployment) error {
	return func(dep *appsv1.Deployment) error {
		raw, standby := dep.Annotations[standbyUntilAnnotation]
		if !standby {
			return nil
		}
		// A flip or a canary may have moved traffic here since the sweep read the Service: a slot that serves
		// all or a share of it is never stopped.
		if protected, err := c.protectedSlot(ctx, namespace, dep); err != nil || protected {
			return err
		}
		until, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return fmt.Errorf("deployment %s: unreadable standby time %q", dep.Name, raw)
		}
		if now.Before(until) {
			return nil
		}
		zero := int32(0)
		dep.Spec.Replicas = &zero
		delete(dep.Annotations, standbyUntilAnnotation)
		return nil
	}
}

// DiscardAppSlot removes a slot that never served, or no longer does, with its Secrets. The slot that
// serves cannot be discarded. The caller holds the app's lease: a flip finishing between the live-slot
// read and the delete is excluded by that lease alone.
func (c *Client) DiscardAppSlot(ctx context.Context, namespace, appName, appID string, slot AppSlot) error {
	if !validSlot(slot) {
		return fmt.Errorf("discard app slot: %q is not a slot", slot)
	}
	live, err := c.liveSlot(ctx, namespace, appName, appID)
	if err != nil {
		return err
	}
	if slot == live {
		return fmt.Errorf("the %s slot serves the app and cannot be discarded", slot)
	}
	name := AppSlotDeploymentName(appName, slot)
	if err := c.deleteOwnedDeployment(ctx, namespace, name, appID); err != nil {
		return err
	}
	for _, secret := range []string{name + appEnvSecretSuffix, name + appPullSecretSuffix} {
		if err := c.clientset.CoreV1().Secrets(namespace).Delete(ctx, secret, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete app secret %s: %w", secret, err)
		}
	}
	return nil
}

// deleteOwnedDeployment deletes the Deployment only if it is still the one read and it is the app's.
func (c *Client) deleteOwnedDeployment(ctx context.Context, namespace, name, appID string) error {
	deployments := c.clientset.AppsV1().Deployments(namespace)
	dep, err := deployments.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf(errReadAppDeployment, err)
	}
	if !ownsApp(dep.Labels, appID) {
		return fmt.Errorf("deployment %s/%s belongs to something other than this app; refusing to delete it", namespace, name)
	}
	options := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &dep.UID, ResourceVersion: &dep.ResourceVersion}}
	if err := deployments.Delete(ctx, name, options); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete app deployment: %w", err)
	}
	return nil
}

// AppSlotState is what the cluster says about an app's two slots: which one serves and the deploy each
// Deployment that exists runs. The cluster, not the database, is the truth (EXC-918).
type AppSlotState struct {
	Live    AppSlot
	Deploys map[AppSlot]string
	// Canary is the idle slot running as a canary (EXC-919), "" for none; CanaryPhase is starting or live.
	Canary      AppSlot
	CanaryPhase string
	// NoService: the app has no Service under this name, so Live is only the default and nothing says where traffic goes.
	NoService bool
}

// AppSlotState reads the live slot from the app's Service and the deploy annotation of each slot's
// Deployment. A slot with no Deployment has no entry; an app never deployed is blue with none.
func (c *Client) AppSlotState(ctx context.Context, namespace string, app *apphost.App) (AppSlotState, error) {
	live, canary, phase, err := c.slotRecord(ctx, namespace, app.Name, app.ID)
	if err != nil {
		return AppSlotState{}, err
	}
	state := AppSlotState{Live: live, Deploys: map[AppSlot]string{}, Canary: canary, CanaryPhase: phase}
	if canary == "" {
		_, err := c.appService(ctx, namespace, app.Name, app.ID)
		state.NoService = apierrors.IsNotFound(err)
	}
	for _, slot := range []AppSlot{SlotBlue, SlotGreen} {
		dep, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, AppSlotDeploymentName(app.Name, slot), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return AppSlotState{}, fmt.Errorf(errReadAppDeployment, err)
		}
		if !ownsApp(dep.Labels, app.ID) {
			return AppSlotState{}, fmt.Errorf(errSlotForeignOwner, ErrAppRollout, dep.Name)
		}
		state.Deploys[slot] = dep.Annotations[appDeployAnnotation]
	}
	return state, nil
}

// OtherSlot is the slot that is not the given one.
func OtherSlot(slot AppSlot) AppSlot { return otherSlot(slot) }

// MarkStandby sets when the copies of a slot that does not serve may stop. It is how a flip that moved
// traffic but could not write the time is finished, and how an idle slot being prepared gets a limit.
func (c *Client) MarkStandby(ctx context.Context, namespace, appName, appID string, slot AppSlot, until time.Time) error {
	if !validSlot(slot) {
		return fmt.Errorf("mark standby: %q is not a slot", slot)
	}
	live, canary, _, err := c.slotRecord(ctx, namespace, appName, appID)
	if err != nil {
		return err
	}
	if slot == live || slot == canary {
		return fmt.Errorf("the %s slot serves the app and cannot be given a time to stop", slot)
	}
	return c.updateAppDeployment(ctx, namespace, AppSlotDeploymentName(appName, slot), func(dep *appsv1.Deployment) error {
		if !ownsApp(dep.Labels, appID) {
			return fmt.Errorf(errSlotForeignOwner, ErrAppRollout, dep.Name)
		}
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		dep.Annotations[standbyUntilAnnotation] = until.UTC().Format(time.RFC3339)
		return nil
	})
}

// StampUnmarkedStandbys gives every slot that runs copies, does not serve and has no stop time one of now
// plus window, and returns how many it stamped. It finishes what a crash between a traffic move and the
// stop time left behind; a slot being prepared carries a time from the moment it is applied, so it is
// never taken for one of these.
func (c *Client) StampUnmarkedStandbys(ctx context.Context, namespace string, now time.Time, window time.Duration) (int, error) {
	list, err := c.clientset.AppsV1().Deployments(namespace).List(ctx, metav1.ListOptions{LabelSelector: "excalibase.io/component=" + appComponentLabel})
	if err != nil {
		return 0, fmt.Errorf("list the slots: %w", err)
	}
	stamped := 0
	var failures []error
	for i := range list.Items {
		dep := &list.Items[i]
		if _, marked := dep.Annotations[standbyUntilAnnotation]; marked || dep.Spec.Replicas == nil || *dep.Spec.Replicas == 0 {
			continue
		}
		protected, err := c.protectedSlot(ctx, namespace, dep)
		if err != nil || protected {
			if err != nil {
				failures = append(failures, err)
			}
			continue
		}
		if err := c.stampIfUnmarked(ctx, namespace, dep.Name, now.Add(window)); err != nil {
			failures = append(failures, err)
			continue
		}
		stamped++
	}
	return stamped, errors.Join(failures...)
}

// stampIfUnmarked stamps on the copy it is handed, so a time written since the list was read is kept.
func (c *Client) stampIfUnmarked(ctx context.Context, namespace, name string, until time.Time) error {
	return c.updateAppDeployment(ctx, namespace, name, func(dep *appsv1.Deployment) error {
		if _, marked := dep.Annotations[standbyUntilAnnotation]; marked {
			return nil
		}
		if dep.Annotations == nil {
			dep.Annotations = map[string]string{}
		}
		dep.Annotations[standbyUntilAnnotation] = until.UTC().Format(time.RFC3339)
		return nil
	})
}
