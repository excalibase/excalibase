package k8s

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
	liveSlotAnnotation = "excalibase.io/live-slot"
)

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
	service, err := c.clientset.CoreV1().Services(namespace).Get(ctx, AppServiceName(appName), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return SlotBlue, nil
	}
	if err != nil {
		return "", fmt.Errorf("read the app's service: %w", err)
	}
	if service.Labels[AppLabelApp] != appID {
		return "", fmt.Errorf("service %s/%s belongs to something other than this app", namespace, service.Name)
	}
	switch slot := AppSlot(service.Annotations[liveSlotAnnotation]); slot {
	case "", SlotBlue:
		return SlotBlue, nil
	case SlotGreen:
		return SlotGreen, nil
	default:
		return "", fmt.Errorf("the app's service names an unknown live slot %q", slot)
	}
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
