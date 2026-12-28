package k8s

import (
	"context"
	"errors"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const wakerUser = "system:serviceaccount:excalibase:excalibase-waker"

// reviewing answers every TokenReview with status, and counts them.
func reviewing(status func(spec authenticationv1.TokenReviewSpec) authenticationv1.TokenReviewStatus) (*fake.Clientset, *int) {
	clientset := fake.NewSimpleClientset()
	calls := 0
	clientset.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		calls++
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview)
		answered := review.DeepCopy()
		answered.Status = status(review.Spec)
		return true, answered, nil
	})
	return clientset, &calls
}

func wakerStatus(user, node string, audiences ...string) authenticationv1.TokenReviewStatus {
	return authenticationv1.TokenReviewStatus{
		Authenticated: true, Audiences: audiences,
		User: authenticationv1.UserInfo{Username: user, Extra: map[string]authenticationv1.ExtraValue{podNodeNameExtra: {node}}},
	}
}

func TestWakerTokens_NameTheServerOfTheWakersToken(t *testing.T) {
	clientset, calls := reviewing(func(spec authenticationv1.TokenReviewSpec) authenticationv1.TokenReviewStatus {
		if spec.Token != "t" || len(spec.Audiences) != 1 || spec.Audiences[0] != "excalibase-waker" {
			return authenticationv1.TokenReviewStatus{}
		}
		return wakerStatus(wakerUser, "node-1", "excalibase-waker")
	})
	tokens := NewWakerTokens(clientset, "excalibase", "excalibase-waker", "excalibase-waker", time.Minute)
	for range 2 {
		if node, err := tokens.WakerNode(context.Background(), "t"); err != nil || node != "node-1" {
			t.Fatalf("node %q, %v", node, err)
		}
	}
	if *calls != 1 {
		t.Fatalf("reviewed %d times; a reviewed token is kept for a while", *calls)
	}
}

func TestWakerTokens_RefuseAnyOtherToken(t *testing.T) {
	for name, status := range map[string]authenticationv1.TokenReviewStatus{
		"unauthenticated": {},
		"not authenticated": func() authenticationv1.TokenReviewStatus {
			s := wakerStatus(wakerUser, "node-1", "excalibase-waker")
			s.Authenticated = false
			return s
		}(),
		"another account":   wakerStatus("system:serviceaccount:excalibase:excalibase-provisioning", "node-1", "excalibase-waker"),
		"another namespace": wakerStatus("system:serviceaccount:org-a:excalibase-waker", "node-1", "excalibase-waker"),
		"another audience":  wakerStatus(wakerUser, "node-1", "https://kubernetes.default.svc"),
		"no server":         wakerStatus(wakerUser, "", "excalibase-waker"),
		"authenticated, failed": func() authenticationv1.TokenReviewStatus {
			s := wakerStatus(wakerUser, "node-1", "excalibase-waker")
			s.Error = "x"
			return s
		}(),
	} {
		clientset, _ := reviewing(func(authenticationv1.TokenReviewSpec) authenticationv1.TokenReviewStatus { return status })
		tokens := NewWakerTokens(clientset, "excalibase", "excalibase-waker", "excalibase-waker", time.Minute)
		if node, err := tokens.WakerNode(context.Background(), "t"); !errors.Is(err, ErrWakerTokenRefused) {
			t.Fatalf("%s: node %q, %v, want refused", name, node, err)
		}
	}
}

func TestWakerTokens_RefusedTokensAreAskedAgain(t *testing.T) {
	clientset, calls := reviewing(func(authenticationv1.TokenReviewSpec) authenticationv1.TokenReviewStatus {
		return authenticationv1.TokenReviewStatus{}
	})
	tokens := NewWakerTokens(clientset, "excalibase", "excalibase-waker", "excalibase-waker", time.Minute)
	_, _ = tokens.WakerNode(context.Background(), "t")
	_, _ = tokens.WakerNode(context.Background(), "t")
	if *calls != 2 {
		t.Fatalf("reviewed %d times", *calls)
	}
}

func TestWakerTokens_AKeptTokenExpires(t *testing.T) {
	clientset, calls := reviewing(func(authenticationv1.TokenReviewSpec) authenticationv1.TokenReviewStatus {
		return wakerStatus(wakerUser, "node-1", "excalibase-waker")
	})
	tokens := NewWakerTokens(clientset, "excalibase", "excalibase-waker", "excalibase-waker", time.Minute)
	now := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)
	tokens.now = func() time.Time { return now }
	_, _ = tokens.WakerNode(context.Background(), "t")
	now = now.Add(61 * time.Second)
	_, _ = tokens.WakerNode(context.Background(), "t")
	if *calls != 2 {
		t.Fatalf("reviewed %d times", *calls)
	}
}
