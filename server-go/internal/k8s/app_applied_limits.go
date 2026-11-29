package k8s

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
)

// AppliedLimits are the plan limits the app's pods and route carry now (EXC-899): the cap on its
// pod template and whether its Ingress refuses upgrades. False when the app has no Deployment.
func (c *Client) AppliedLimits(ctx context.Context, namespace string, app *apphost.App) (config.PlanLimits, bool, error) {
	deployment, err := c.clientset.AppsV1().Deployments(namespace).Get(ctx, AppObjectName(app.Name), metav1.GetOptions{})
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
