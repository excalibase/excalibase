package k8s

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CanaryStatus says whether the deploy is recorded as a running canary.
type CanaryStatus func(ctx context.Context, deployID string) (bool, error)

// SetCanaryStatus lets a recreated Service get its canary back; without it none is rebuilt.
func (c *Client) SetCanaryStatus(status CanaryStatus) { c.canaryStatus = status }

// rebuildCanary gives a Service being created again the live canary its Deployments still run (EXC-919): the
// one Deployment of the app with canary-until is the canary and the other slot serves, as OpenCanary left them. A
// Deployment whose deploy is no longer recorded as a canary, such as one promoted by a server that then died, is not.
// Two that both claim it, or a live slot named that is the canary's, is refused: guessing could route a visitor
// to a version nobody chose.
func (c *Client) rebuildCanary(ctx context.Context, namespace string, service *corev1.Service) error {
	if c.canaryStatus == nil {
		return nil
	}
	appName := service.Labels[AppLabelName]
	claims, err := c.runningCanarySlots(ctx, namespace, appName, service.Labels[AppLabelApp])
	if err != nil {
		return err
	}
	switch len(claims) {
	case 0:
		return nil
	case 1:
	default:
		return fmt.Errorf("rebuild the app's service: both slots of %s claim to be its canary; abort it and deploy again", appName)
	}
	canary := claims[0]
	live := SlotBlue
	if canary == SlotBlue {
		live = SlotGreen
	}
	if named := service.Annotations[liveSlotAnnotation]; named != "" && named != string(live) {
		return fmt.Errorf("rebuild the app's service: it would serve %s, which runs the app's canary", named)
	}
	if service.Annotations == nil {
		service.Annotations = map[string]string{}
	}
	service.Annotations[liveSlotAnnotation] = string(live)
	service.Annotations[canarySlotAnnotation] = string(canary)
	service.Annotations[canaryPhaseAnnotation] = CanaryLive
	service.Annotations[canarySinceAnnotation] = time.Now().UTC().Format(time.RFC3339)
	return selectServing(service)
}

// runningCanarySlots are the slots of the app whose Deployment claims to be its canary and whose deploy is recorded as one.
func (c *Client) runningCanarySlots(ctx context.Context, namespace, appName, appID string) ([]AppSlot, error) {
	var claims []AppSlot
	for _, slot := range []AppSlot{SlotBlue, SlotGreen} {
		dep, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, AppSlotDeploymentName(appName, slot), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf(errReadAppDeployment, err)
		}
		if _, claimed := dep.Annotations[canaryUntilAnnotation]; !claimed || !ownsApp(dep.Labels, appID) {
			continue
		}
		running, err := c.canaryStatus(ctx, dep.Annotations[appDeployAnnotation])
		if err != nil {
			return nil, fmt.Errorf("rebuild the app's service: ask whether its canary still runs: %w", err)
		}
		if running {
			claims = append(claims, slot)
		}
	}
	return claims, nil
}
