package k8s

import (
	"context"
	"fmt"
	"maps"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
)

// appPausedRouteAnnotation marks an app's Service while the edge answers the paused page for it.
const appPausedRouteAnnotation = "excalibase.io/paused-route"

// pausedPageRule is what the edge answers for a paused or stopped app, in the Service's backend snippet,
// which holds for the app's own host and every custom domain whichever Ingress owns the backend. The
// host keeps its Ingress and certificate: an Ingress that goes leaves the host with no certificate of
// its own, and the edge then shows a stranger whatever certificate it loaded first.
const pausedPageRule = `http-request return status 503 content-type "text/html; charset=utf-8" hdr Cache-Control "no-store" hdr Retry-After "3600" string "<!doctype html><title>Paused</title><h1>This app is paused</h1><p>It is not running now. It comes back when its owner resumes it.</p>"`

// pageAppServices makes the Services the selector names answer the paused page, or stop doing so.
// The rest of a Service's snippet (the plan's edge limit) is kept.
func (c *Client) pageAppServices(ctx context.Context, namespace, selector string, paused bool) error {
	services := c.clientset.CoreV1().Services(namespace)
	list, err := services.List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("list app services: %w", err)
	}
	for _, name := range namesOf(list.Items) {
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			svc, err := services.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return err
			}
			updated := svc.DeepCopy()
			setPausedPage(updated, paused)
			_, err = services.Update(ctx, updated, metav1.UpdateOptions{})
			return err
		})
		if err != nil {
			return fmt.Errorf("page app service %s: %w", name, err)
		}
	}
	return nil
}

func setPausedPage(svc *corev1.Service, paused bool) {
	lines := []string{}
	for _, line := range strings.Split(svc.Annotations[haproxyBackendSnippet], "\n") {
		if line != "" && line != pausedPageRule {
			lines = append(lines, line)
		}
	}
	annotations := maps.Clone(svc.Annotations)
	if annotations == nil {
		annotations = map[string]string{}
	}
	if paused {
		lines = append(lines, pausedPageRule)
		annotations[appPausedRouteAnnotation] = "true"
	} else {
		delete(annotations, appPausedRouteAnnotation)
	}
	if len(lines) == 0 {
		delete(annotations, haproxyBackendSnippet)
	} else {
		annotations[haproxyBackendSnippet] = strings.Join(lines, "\n")
	}
	svc.Annotations = annotations
}
