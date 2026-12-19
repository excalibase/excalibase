package k8s

import (
	"context"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

const retryHost = "a.example.com"

func ownedBy(kind, name, uid string) []any {
	return []any{map[string]any{"apiVersion": "x/v1", "kind": kind, "name": name, "uid": uid, "controller": true}}
}

func createAcme(t *testing.T, c *Client, gvrKind string, obj map[string]any) {
	t.Helper()
	gvr := map[string]struct{ g, r string }{
		"CertificateRequest": {"cert-manager.io", "certificaterequests"},
		"Order":              {"acme.cert-manager.io", "orders"},
		"Challenge":          {"acme.cert-manager.io", "challenges"},
	}[gvrKind]
	res := c.dynamicClient.Resource(schema.GroupVersionResource{Group: gvr.g, Version: "v1", Resource: gvr.r}).Namespace(testNamespace)
	if _, err := res.Create(context.Background(), &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// an ACME attempt for the domain's certificate: request -> order -> challenge.
// states are the order's state, the challenge's state and the challenge's reason.
func seedAttempt(t *testing.T, c *Client, certName, requestName string, created time.Time, states [3]string) {
	t.Helper()
	cert, err := c.dynamicClient.Resource(CertificateGVR).Namespace(testNamespace).Get(context.Background(), certName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	meta := func(name, uid string, owner []any) map[string]any {
		m := map[string]any{"name": name, "namespace": testNamespace, "uid": uid, "creationTimestamp": created.UTC().Format(time.RFC3339)}
		if owner != nil {
			m["ownerReferences"] = owner
		}
		return m
	}
	createAcme(t, c, "CertificateRequest", map[string]any{"apiVersion": "cert-manager.io/v1", "kind": "CertificateRequest",
		"metadata": meta(requestName, "uid-"+requestName, ownedBy("Certificate", certName, string(cert.GetUID())))})
	createAcme(t, c, "Order", map[string]any{"apiVersion": "acme.cert-manager.io/v1", "kind": "Order",
		"metadata": meta(requestName+"-order", "uid-"+requestName+"-order", ownedBy("CertificateRequest", requestName, "uid-"+requestName)),
		"status":   map[string]any{"state": states[0]}})
	createAcme(t, c, "Challenge", map[string]any{"apiVersion": "acme.cert-manager.io/v1", "kind": "Challenge",
		"metadata": meta(requestName+"-chal", "uid-"+requestName+"-chal", ownedBy("Order", requestName+"-order", "uid-"+requestName+"-order")),
		"status":   map[string]any{"state": states[1], "reason": states[2]}})
}

func syncedDomainCert(t *testing.T, c *Client) string {
	t.Helper()
	app := fullApp()
	if err := c.SyncAppDomains(context.Background(), testNamespace, app, []string{retryHost}, testDomainOptions); err != nil {
		t.Fatal(err)
	}
	name := AppDomainObjectName(app.Name, retryHost)
	cert, _ := c.dynamicClient.Resource(CertificateGVR).Namespace(testNamespace).Get(context.Background(), name, metav1.GetOptions{})
	cert.SetUID(types.UID("uid-cert"))
	if _, err := c.dynamicClient.Resource(CertificateGVR).Namespace(testNamespace).Update(context.Background(), cert, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	return name
}

// cert-manager never retries a challenge that ended in error, so the state must
// name it and the request it belongs to; a pending one is left alone.
func TestAppDomainCertificate_NamesAnErroredAttempt(t *testing.T) {
	const wedged = "unexpected non-ACME API error: context deadline exceeded"
	for name, tc := range map[string]struct{ order, challenge, reason, want string }{
		"errored challenge": {"pending", "errored", wedged, wedged},
		"invalid challenge": {"pending", "invalid", "403 unauthorized", "403 unauthorized"},
		"errored order":     {"errored", "pending", "", "errored"},
		"still pending":     {"pending", "pending", "waiting", ""},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := newLifecycleFakeClient()
			cert := syncedDomainCert(t, c)
			created := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			seedAttempt(t, c, cert, "req-1", created, [3]string{tc.order, tc.challenge, tc.reason})
			state, err := c.AppDomainCertificate(context.Background(), testNamespace, fullApp().Name, retryHost)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if state.AcmeError != "" {
					t.Fatalf("a pending attempt read as failed: %+v", state)
				}
				return
			}
			if state.RequestName != "req-1" || state.RequestUID != "uid-req-1" || !state.RequestCreated.Equal(created) ||
				!strings.Contains(state.AcmeError, tc.want) {
				t.Fatalf("state = %+v", state)
			}
		})
	}
}

// Only the latest request counts: an older errored one that cert-manager has
// replaced says nothing about the attempt now running.
func TestAppDomainCertificate_OnlyTheLatestRequestCounts(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	cert := syncedDomainCert(t, c)
	seedAttempt(t, c, cert, "req-z", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), [3]string{"errored", "errored", "old"})
	seedAttempt(t, c, cert, "req-a", time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), [3]string{"pending", "pending", ""})
	state, err := c.AppDomainCertificate(context.Background(), testNamespace, fullApp().Name, retryHost)
	if err != nil || state.AcmeError != "" {
		t.Fatalf("state = %+v err = %v", state, err)
	}
}

func TestRetryCertificateRequest_DeletesOnlyTheRequestItWasShown(t *testing.T) {
	c, _ := newLifecycleFakeClient()
	cert := syncedDomainCert(t, c)
	seedAttempt(t, c, cert, "req-1", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), [3]string{"pending", "errored", "x"})
	reqs := c.dynamicClient.Resource(CertificateRequestGVR).Namespace(testNamespace)
	if err := c.RetryCertificateRequest(context.Background(), testNamespace, "req-1", "uid-someone-else"); err == nil {
		t.Fatal("a request that is no longer the one that was read must not be deleted")
	}
	if _, err := reqs.Get(context.Background(), "req-1", metav1.GetOptions{}); err != nil {
		t.Fatalf("deleted despite a different uid: %v", err)
	}
	if err := c.RetryCertificateRequest(context.Background(), testNamespace, "req-1", "uid-req-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := reqs.Get(context.Background(), "req-1", metav1.GetOptions{}); err == nil {
		t.Fatal("the errored request is still there")
	}
}
