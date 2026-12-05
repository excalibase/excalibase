package k8s

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
)

// AppliedLimits are the plan limits the app's pods and route carry now (EXC-899): the cap on its
// pod template and whether its Ingress refuses upgrades. False when the app has no Deployment.
func (c *Client) AppliedLimits(ctx context.Context, namespace string, app *apphost.App) (config.PlanLimits, bool, error) {
	name, err := c.liveDeploymentName(ctx, namespace, app.Name, app.ID)
	if err != nil {
		return config.PlanLimits{}, false, err
	}
	deployment, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return config.PlanLimits{}, false, nil
	}
	if err != nil {
		return config.PlanLimits{}, false, fmt.Errorf("read app deployment: %w", err)
	}
	limits := config.PlanLimits{}
	if bits, err := strconv.ParseInt(deployment.Spec.Template.Annotations[egressBandwidthAnnotation], 10, 64); err == nil && bits > 0 {
		limits.EgressBitsPerSecond = bits
	}
	if app.Internal {
		return limits, true, nil
	}
	ingress, err := c.clientset.NetworkingV1().Ingresses(namespace).Get(ctx, AppObjectName(app.Name), metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return config.PlanLimits{}, false, fmt.Errorf("read app ingress: %w", err)
	}
	if err == nil {
		limits.DenyWebSocket = strings.Contains(ingress.Annotations[haproxyBackendSnippet], denyWebSocketSnippet)
	}
	return limits, true, nil
}

// appLimitsRolloutTimeout bounds the wait for the pods a changed cap replaces.
const appLimitsRolloutTimeout = 10 * time.Minute

// ApplyAppLimits brings a running app to limits in place, with no deploy of its own (EXC-899): the
// route (the Service's edge cap and the Ingress's upgrade block) is patched where it stands, and
// only the pod template's cap annotation changes on the Deployment, which rolls the pods and is
// waited for. No image is resolved, no pre-deploy runs and no deploy record is made.
func (c *Client) ApplyAppLimits(ctx context.Context, namespace string, app *apphost.App, limits config.PlanLimits, opts AppRouteOptions) error {
	opts.DenyWebSocket, opts.EgressBitsPerSecond = limits.DenyWebSocket, limits.EgressBitsPerSecond
	if err := c.RestoreAppRoute(ctx, namespace, app, opts); err != nil {
		return fmt.Errorf("patch the app's route: %w", err)
	}
	names, err := c.slotDeploymentNames(ctx, namespace, app.Name, app.ID)
	if err != nil {
		return err
	}
	// The live slot must exist; a standby is capped too, so a switch back never serves uncapped.
	for position, name := range names {
		if err := c.capAppDeployment(ctx, namespace, name, limits, position == 0); err != nil {
			return err
		}
	}
	return nil
}

// capAppDeployment brings one slot's pod template to the cap and waits for the pods it replaces.
// A slot that does not exist is skipped unless required.
func (c *Client) capAppDeployment(ctx context.Context, namespace, name string, limits config.PlanLimits, required bool) error {
	deployments := c.clientset.AppsV1().Deployments(namespace)
	deployment, err := deployments.Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) && !required {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read app deployment: %w", err)
	}
	patched := deployment.DeepCopy()
	limitDenoEgress(patched, DenoRuntimeSpec{EgressBitsPerSecond: limits.EgressBitsPerSecond})
	if patched.Spec.Template.Annotations[egressBandwidthAnnotation] == deployment.Spec.Template.Annotations[egressBandwidthAnnotation] {
		return nil
	}
	if _, err := deployments.Update(ctx, patched, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("patch app deployment: %w", err)
	}
	if replicasOf(patched) == 0 {
		return nil
	}
	return c.waitForApp(ctx, namespace, name, "", appLimitsRolloutTimeout)
}

// LiveAppDeploy is the deploy the app's Deployment was last applied for.
func (c *Client) LiveAppDeploy(ctx context.Context, namespace string, app *apphost.App) (string, error) {
	name, err := c.liveDeploymentName(ctx, namespace, app.Name, app.ID)
	if err != nil {
		return "", err
	}
	deployment, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the app's live deploy: %w", err)
	}
	return deployment.Annotations[appDeployAnnotation], nil
}
