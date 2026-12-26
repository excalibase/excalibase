package k8s

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/util/retry"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

const (
	// hostTLSLabel marks an app's own-hostname Certificate: pending until its
	// Ingress serves it, so the sweep lists only what it still has to attach.
	hostTLSLabel   = "excalibase.io/host-tls"
	hostTLSPending = "pending"
	hostTLSServed  = "served"

	haproxySSLRedirect = "haproxy.org/ssl-redirect"
)

// httpsRedirectAnnotations send plain HTTP to HTTPS with 308, so a POST keeps
// its method and body. The controller's own redirect is off: it answers 301 and
// names the port it listens on inside its pod (8443), which forced an explicit
// :443 into every Location. The snippet redirects to the host the client asked
// for, with no port, on the backend that serves it.
var httpsRedirectAnnotations = map[string]string{
	haproxySSLRedirect:    "false",
	haproxyBackendSnippet: httpsRedirectSnippet,
}

const (
	haproxyBackendSnippet = "haproxy.org/backend-config-snippet"
	httpsRedirectSnippet  = `http-request redirect location https://%[req.hdr(host),field(1,:)]%[pathq] code 308 unless { ssl_fc }`
	// noindexSnippet keeps a pull request preview's link out of search indexes whatever its code answers: it replaces
	// any X-Robots-Tag the app sets, redirect, deny and 503 included; the sites router does the same for a site's preview.
	noindexSnippet = `http-after-response set-header X-Robots-Tag "noindex, nofollow"`
	// denyWebSocketSnippet refuses any protocol switch before the request reaches the app:
	// an Upgrade header of any kind (websocket, h2c and every tunnel a client names) and a
	// CONNECT, which HTTP/2 WebSockets use. Naming only "websocket" left a free tunnel.
	denyWebSocketSnippet = `http-request deny deny_status 403 if { req.hdr(Upgrade) -m found } || { req.hdr(Connection) -i -m sub upgrade } || { method CONNECT }`
	// One visitor's requests to one app: 1000 in 10 seconds, so a page may load hundreds of files at
	// once while a flood is refused (EXC-1319). Each edge pod counts for itself. An IPv6 visitor holds a
	// whole /64, so that is what is counted. sc1, as the controller's own limits use sc0.
	visitorRequestCounter = "http_req_rate(10s)"
	countVisitorSnippet   = "http-request track-sc1 src,ipmask(32,64)"
	refuseVisitorSnippet  = `http-request return status 429 content-type text/plain string "Too many requests. Wait a few seconds and try again." hdr Retry-After 10 if { sc1_http_req_rate gt 1000 }`
)

// edgeLimitAnnotations put the app's edge limits on its Service, in the backend snippet the
// ingress controller applies to the Service's backend: how many requests one visitor may send,
// and the plan's response rate. They are not on an Ingress: the controller lets the oldest
// Ingress of a Service own the backend and drops the snippets of the others, so a rule there
// would vanish for every host when that Ingress is re-created, while a Service's own snippet
// holds whichever Ingress owns the backend, custom domains included. A backend has one table,
// so both limits share it: a row per visitor, and one row "app" every connection shares
// (HAProxy 2.7+ bwlim-out; the controller the platform pins ships 3.2). No cap: no response
// limit. An internal service (no edge): no rules.
func edgeLimitAnnotations(app *apphost.App, bitsPerSecond int64) map[string]string {
	if app.Internal {
		return nil
	}
	stored := visitorRequestCounter
	if bitsPerSecond > 0 {
		stored += ",bytes_out_rate(1s)"
	}
	rules := []string{"stick-table type string len 45 size 20k expire 1m store " + stored, countVisitorSnippet, refuseVisitorSnippet}
	if bitsPerSecond > 0 {
		rules = append(rules,
			fmt.Sprintf("filter bwlim-out plan-egress limit %d key str(app)", max(bitsPerSecond/8, 1)),
			"http-response set-bandwidth-limit plan-egress")
	}
	return map[string]string{haproxyBackendSnippet: strings.Join(rules, "\n")}
}

// addBackendSnippet puts one rule into the Ingress's backend snippet beside the
// ones already there: the controller reads a single annotation, so every rule
// that lives in it is composed here and none overwrites another.
func addBackendSnippet(ingress *networkingv1.Ingress, rule string) {
	existing := ingress.Annotations[haproxyBackendSnippet]
	for _, line := range strings.Split(existing, "\n") {
		if line == rule {
			return
		}
	}
	if existing != "" {
		rule = existing + "\n" + rule
	}
	addAnnotations(ingress, map[string]string{haproxyBackendSnippet: rule})
}

// hstsAnnotations make browsers keep to HTTPS on an app's platform hostname for a
// year. No preload: that is a commitment for the whole registered domain.
var hstsAnnotations = map[string]string{
	"haproxy.org/response-set-header": `Strict-Transport-Security "max-age=31536000; includeSubDomains"`,
}

// ErrNoCertificate: the app's hostname has no certificate (not deployed, internal, or no issuer).
var ErrNoCertificate = errors.New("the app's hostname has no certificate")

// AppHostTLSSecretName holds the key and certificate of the app's own hostname.
func AppHostTLSSecretName(appName string) string { return AppObjectName(appName) + "-tls" }

// buildAppHostCertificate is named after the app's Ingress, so the sweep finds the route it belongs to.
func buildAppHostCertificate(namespace string, app *apphost.App, host, issuer string) *unstructured.Unstructured {
	labels := appLabels(app)
	labels[hostTLSLabel] = hostTLSPending
	return buildCertificate(namespace, AppObjectName(app.Name), host, issuer, labels, appLabels(app))
}

// serveTLS attaches an issued certificate and redirects HTTP to it.
func serveTLS(ingress *networkingv1.Ingress, host, secretName string) {
	ingress.Spec.TLS = []networkingv1.IngressTLS{{Hosts: []string{host}, SecretName: secretName}}
	addHTTPSRedirect(ingress)
}

// addHTTPSRedirect turns off the controller's redirect and adds ours to the snippet.
func addHTTPSRedirect(ingress *networkingv1.Ingress) {
	addAnnotations(ingress, map[string]string{haproxySSLRedirect: "false"})
	addBackendSnippet(ingress, httpsRedirectSnippet)
}

// serveAppHostTLS is serveTLS for the app's platform hostname, which also gets HSTS.
func serveAppHostTLS(ingress *networkingv1.Ingress, host, secretName string) {
	serveTLS(ingress, host, secretName)
	addAnnotations(ingress, hstsAnnotations)
}

// serveWildcardTLS redirects and pins HTTPS for a host the edge's wildcard
// certificate already serves: there is no per-host secret to name.
func serveWildcardTLS(ingress *networkingv1.Ingress) {
	addHTTPSRedirect(ingress)
	addAnnotations(ingress, hstsAnnotations)
}

func addAnnotations(ingress *networkingv1.Ingress, annotations map[string]string) {
	if ingress.Annotations == nil {
		ingress.Annotations = map[string]string{}
	}
	maps.Copy(ingress.Annotations, annotations)
}

// withRedirectAnnotationsOf keeps existing's other annotations and takes the redirect ones from desired.
func withRedirectAnnotationsOf(existing, desired map[string]string) map[string]string {
	merged := maps.Clone(existing)
	if merged == nil {
		merged = map[string]string{}
	}
	for _, managed := range []map[string]string{httpsRedirectAnnotations, hstsAnnotations} {
		for key := range managed {
			delete(merged, key)
			if value, ok := desired[key]; ok {
				merged[key] = value
			}
		}
	}
	return merged
}

// applyAppHostRoute serves the hostname over HTTPS only once its key exists:
// before that a redirect would send the HTTP-01 challenge to HTTPS. The
// Certificate is written after the Ingress, so a pending label always follows
// an Ingress still without TLS and the sweep attaches it later.
func (c *Client) applyAppHostRoute(ctx context.Context, namespace string, workload *AppWorkload) error {
	ingress := workload.Ingress
	if workload.HostCertificate == nil {
		if err := c.applyAppIngress(ctx, namespace, ingress); err != nil {
			return err
		}
		if workload.dropHostCertificate {
			return c.dropAppHostCertificate(ctx, namespace, ingress.Name)
		}
		return nil
	}
	if err := c.applyCiliumPolicy(ctx, namespace, workload.AcmeSolverPolicy, "ACME solver policy"); err != nil {
		return err
	}
	secretName, _, _ := unstructured.NestedString(workload.HostCertificate.Object, "spec", "secretName")
	_, err := c.clientset.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("read app certificate secret: %w", err)
	}
	issued := err == nil
	cert := workload.HostCertificate.DeepCopy()
	if issued {
		ingress = ingress.DeepCopy()
		serveAppHostTLS(ingress, ingress.Spec.Rules[0].Host, secretName)
		labels := cert.GetLabels()
		labels[hostTLSLabel] = hostTLSServed
		cert.SetLabels(labels)
	}
	if err := c.applyAppIngress(ctx, namespace, ingress); err != nil {
		return err
	}
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return c.applyUnstructured(ctx, CertificateGVR, namespace, cert, "app certificate")
	})
}

// dropAppHostCertificate removes the certificate named after the app's
// objects before its key, so cert-manager does not issue it again.
func (c *Client) dropAppHostCertificate(ctx context.Context, namespace, objectName string) error {
	err := c.dynamicClient.Resource(CertificateGVR).Namespace(namespace).Delete(ctx, objectName, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete app certificate: %w", err)
	}
	err = c.clientset.CoreV1().Secrets(namespace).Delete(ctx, objectName+"-tls", metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete app certificate secret: %w", err)
	}
	return nil
}

// AttachIssuedAppHostCertificates serves every app hostname whose certificate
// has been issued since its Ingress was written. One cluster-wide list per
// sweep, of pending certificates only.
func (c *Client) AttachIssuedAppHostCertificates(ctx context.Context) error {
	certs := c.dynamicClient.Resource(CertificateGVR).Namespace(metav1.NamespaceAll)
	selector := hostTLSLabel + "=" + hostTLSPending + ",app.kubernetes.io/managed-by=" + appManagedByValue
	list, err := certs.List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return fmt.Errorf("list app certificates: %w", err)
	}
	var errs []error
	for i := range list.Items {
		cert := &list.Items[i]
		if !certificateState(cert).Ready {
			continue
		}
		if err := c.serveIssuedHostCertificate(ctx, cert); err != nil {
			errs = append(errs, fmt.Errorf("%s/%s: %w", cert.GetNamespace(), cert.GetName(), err))
		}
	}
	return errors.Join(errs...)
}

// serveIssuedHostCertificate changes only the Ingress the same app rendered for
// the certificate's host; a conflicting write by a deploy is retried next sweep.
func (c *Client) serveIssuedHostCertificate(ctx context.Context, cert *unstructured.Unstructured) error {
	namespace := cert.GetNamespace()
	ingresses := c.clientset.NetworkingV1().Ingresses(namespace)
	ingress, err := ingresses.Get(ctx, cert.GetName(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read app ingress: %w", err)
	}
	hosts, _, _ := unstructured.NestedStringSlice(cert.Object, "spec", "dnsNames")
	secretName, _, _ := unstructured.NestedString(cert.Object, "spec", "secretName")
	if !sameAppOwner(ingress.Labels, cert.GetLabels()) || len(hosts) != 1 ||
		len(ingress.Spec.Rules) != 1 || ingress.Spec.Rules[0].Host != hosts[0] {
		return nil
	}
	serveAppHostTLS(ingress, hosts[0], secretName)
	if _, err := ingresses.Update(ctx, ingress, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("serve app certificate: %w", err)
	}
	served := cert.DeepCopy()
	labels := served.GetLabels()
	labels[hostTLSLabel] = hostTLSServed
	served.SetLabels(labels)
	if _, err := c.dynamicClient.Resource(CertificateGVR).Namespace(namespace).Update(ctx, served, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("mark app certificate served: %w", err)
	}
	return nil
}

// AppHostCertificate reports whether the app's own hostname has its certificate, or why issuing failed.
// Ready means served: an issued certificate the Ingress does not name yet (still pending) is not.
func (c *Client) AppHostCertificate(ctx context.Context, namespace, appName string) (CertificateState, error) {
	cert, err := c.dynamicClient.Resource(CertificateGVR).Namespace(namespace).Get(ctx, AppObjectName(appName), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return CertificateState{}, ErrNoCertificate
	}
	if err != nil {
		return CertificateState{}, fmt.Errorf("read app certificate: %w", err)
	}
	state := certificateState(cert)
	if cert.GetLabels()[hostTLSLabel] == hostTLSPending {
		state.Ready = false
	}
	return state, nil
}
