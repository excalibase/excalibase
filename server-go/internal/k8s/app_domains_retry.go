package k8s

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

var (
	CertificateRequestGVR = schema.GroupVersionResource{Group: certManagerGroup, Version: "v1", Resource: "certificaterequests"}
	OrderGVR              = schema.GroupVersionResource{Group: "acme.cert-manager.io", Version: "v1", Resource: "orders"}
	ChallengeGVR          = schema.GroupVersionResource{Group: "acme.cert-manager.io", Version: "v1", Resource: "challenges"}
)

const (
	stateField       = "state"
	certManagerGroup = "cert-manager.io"
)

const certRevisionAnnotation = "cert-manager.io/certificate-revision"

// acmeAttempt is the latest CertificateRequest of a certificate, and why its ACME order
// ended in error, if it did. cert-manager never retries an errored challenge inside an
// order, and an order with one stays pending for ever.
type acmeAttempt struct {
	Name, UID string
	Created   time.Time
	Error     string
}

// latestAttempt reads the certificate's newest CertificateRequest and walks its Orders and
// Challenges (each owned by the one before). Nothing here deletes anything.
func (c *Client) latestAttempt(ctx context.Context, namespace string, cert *unstructured.Unstructured) (acmeAttempt, error) {
	requests, err := c.dynamicClient.Resource(CertificateRequestGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return acmeAttempt{}, fmt.Errorf("list certificate requests: %w", err)
	}
	var latest *unstructured.Unstructured
	for i := range requests.Items {
		request := &requests.Items[i]
		if ownedByUID(request, cert.GetUID()) && (latest == nil || newerRequest(request, latest)) {
			latest = request
		}
	}
	if latest == nil {
		return acmeAttempt{}, nil
	}
	attempt := acmeAttempt{Name: latest.GetName(), UID: string(latest.GetUID()), Created: latest.GetCreationTimestamp().Time}
	attempt.Error, err = c.erroredReason(ctx, namespace, latest)
	return attempt, err
}

func ownedByUID(obj *unstructured.Unstructured, uid types.UID) bool {
	if uid == "" {
		return false
	}
	for _, owner := range obj.GetOwnerReferences() {
		if owner.UID == uid {
			return true
		}
	}
	return false
}

func newerRequest(a, b *unstructured.Unstructured) bool {
	ra, errA := strconv.Atoi(a.GetAnnotations()[certRevisionAnnotation])
	rb, errB := strconv.Atoi(b.GetAnnotations()[certRevisionAnnotation])
	if errA == nil && errB == nil && ra != rb {
		return ra > rb
	}
	return a.GetCreationTimestamp().After(b.GetCreationTimestamp().Time)
}

// erroredReason is what an errored or invalid Order or Challenge of the request says.
func (c *Client) erroredReason(ctx context.Context, namespace string, request *unstructured.Unstructured) (string, error) {
	orders, err := c.dynamicClient.Resource(OrderGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list orders: %w", err)
	}
	for i := range orders.Items {
		order := &orders.Items[i]
		if !ownedByUID(order, request.GetUID()) {
			continue
		}
		if reason, err := c.erroredChallenge(ctx, namespace, order); reason != "" || err != nil {
			return reason, err
		}
		if state, _, _ := unstructured.NestedString(order.Object, statusField, stateField); failedState(state) {
			return "the order is " + state, nil
		}
	}
	return "", nil
}

func (c *Client) erroredChallenge(ctx context.Context, namespace string, order *unstructured.Unstructured) (string, error) {
	challenges, err := c.dynamicClient.Resource(ChallengeGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list challenges: %w", err)
	}
	for i := range challenges.Items {
		challenge := &challenges.Items[i]
		state, _, _ := unstructured.NestedString(challenge.Object, statusField, stateField)
		if !ownedByUID(challenge, order.GetUID()) || !failedState(state) {
			continue
		}
		reason, _, _ := unstructured.NestedString(challenge.Object, statusField, "reason")
		if reason == "" {
			reason = "the challenge is " + state
		}
		return reason, nil
	}
	return "", nil
}

func failedState(state string) bool { return state == "errored" || state == "invalid" }

// RetryCertificateRequest deletes the request so cert-manager starts a fresh order for the
// certificate. It deletes only the request with this uid, the one the caller read.
func (c *Client) RetryCertificateRequest(ctx context.Context, namespace, name, uid string) error {
	requests := c.dynamicClient.Resource(CertificateRequestGVR).Namespace(namespace)
	current, err := requests.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read certificate request %s: %w", name, err)
	}
	if string(current.GetUID()) != uid {
		return fmt.Errorf("certificate request %s is no longer the one that was read", name)
	}
	precondition := types.UID(uid)
	if err := requests.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &precondition}}); err != nil {
		return fmt.Errorf("delete certificate request %s: %w", name, err)
	}
	return nil
}

// withAttempt adds the latest attempt to a not-ready state. cert-manager objects the platform
// cannot read (no permission, a blip) leave the state as it was: never a reason to retry.
func (c *Client) withAttempt(ctx context.Context, namespace string, cert *unstructured.Unstructured, state CertificateState) CertificateState {
	if state.Ready {
		return state
	}
	attempt, err := c.latestAttempt(ctx, namespace, cert)
	if err != nil {
		log.Printf("certificate %s/%s: read its ACME attempt: %v", namespace, cert.GetName(), err)
		return state
	}
	state.RequestName, state.RequestUID, state.RequestCreated, state.AcmeError = attempt.Name, attempt.UID, attempt.Created, attempt.Error
	return state
}
