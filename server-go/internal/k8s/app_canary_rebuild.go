package k8s

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// rebuildCanary gives a Service being created again the live canary its Deployments still run (EXC-919): the
// one Deployment of the app with canary-until is the canary and the other slot serves, as OpenCanary left them.
// Two that both claim it, or a live slot named that is the canary's, is refused: guessing could route a visitor
// to a version nobody chose.
func (c *Client) rebuildCanary(ctx context.Context, namespace string, service *corev1.Service) error {
	appName, appID := service.Labels[AppLabelName], service.Labels[AppLabelApp]
	var claims []AppSlot
	for _, slot := range []AppSlot{SlotBlue, SlotGreen} {
		dep, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, AppSlotDeploymentName(appName, slot), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf(errReadAppDeployment, err)
		}
		if _, claimed := dep.Annotations[canaryUntilAnnotation]; claimed && ownsApp(dep.Labels, appID) {
			claims = append(claims, slot)
		}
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
