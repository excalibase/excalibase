package k8s

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// podNodeNameExtra is the server a bound service account token's pod runs on.
const podNodeNameExtra = "authentication.kubernetes.io/node-name"

// maxKeptWakerTokens bounds the reviewed tokens kept in memory.
const maxKeptWakerTokens = 1024

// WakerTokens checks a waker's projected token with a TokenReview (EXC-995):
// it must be the waker service account's, bound to the audience, and its pod's
// server is the server the waker answers for.
type WakerTokens struct {
	clientset kubernetes.Interface
	username  string
	audience  string
	keep      time.Duration
	now       func() time.Time
	mu        sync.Mutex
	reviewed  map[[32]byte]keptWakerToken
}

type keptWakerToken struct {
	node    string
	expires time.Time
}

// NewWakerTokens checks tokens of namespace/serviceAccount for audience, and
// keeps an accepted token for keep.
func NewWakerTokens(clientset kubernetes.Interface, namespace, serviceAccount, audience string, keep time.Duration) *WakerTokens {
	return &WakerTokens{
		clientset: clientset, username: "system:serviceaccount:" + namespace + ":" + serviceAccount,
		audience: audience, keep: keep, now: time.Now, reviewed: map[[32]byte]keptWakerToken{},
	}
}

// ErrWakerTokenRefused is a review that answered: the token is not a waker's. A
// review that could not be made is any other error.
var ErrWakerTokenRefused = errors.New("not the waker's token")

// WakerNode returns the server of the waker holding token.
func (w *WakerTokens) WakerNode(ctx context.Context, token string) (string, error) {
	key := sha256.Sum256([]byte(token))
	if node, kept := w.kept(key); kept {
		return node, nil
	}
	review, err := w.clientset.AuthenticationV1().TokenReviews().Create(ctx, &authenticationv1.TokenReview{
		Spec: authenticationv1.TokenReviewSpec{Token: token, Audiences: []string{w.audience}},
	}, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("review the waker token: %w", err)
	}
	node, err := w.nodeOf(review.Status)
	if err != nil {
		return "", err
	}
	w.remember(key, node)
	return node, nil
}

func (w *WakerTokens) nodeOf(status authenticationv1.TokenReviewStatus) (string, error) {
	switch {
	case !status.Authenticated || status.Error != "":
		return "", fmt.Errorf("%w: the token is not authenticated", ErrWakerTokenRefused)
	case !slices.Contains(status.Audiences, w.audience):
		return "", fmt.Errorf("%w: the token is not for the waker", ErrWakerTokenRefused)
	case status.User.Username != w.username:
		return "", fmt.Errorf("%w: the token is not the waker's", ErrWakerTokenRefused)
	}
	nodes := status.User.Extra[podNodeNameExtra]
	if len(nodes) != 1 || nodes[0] == "" {
		return "", fmt.Errorf("%w: the token names no server", ErrWakerTokenRefused)
	}
	return nodes[0], nil
}

func (w *WakerTokens) kept(key [32]byte) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	kept, found := w.reviewed[key]
	if !found || !w.now().Before(kept.expires) {
		return "", false
	}
	return kept.node, true
}

func (w *WakerTokens) remember(key [32]byte, node string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.reviewed) >= maxKeptWakerTokens {
		clear(w.reviewed)
	}
	w.reviewed[key] = keptWakerToken{node: node, expires: w.now().Add(w.keep)}
}
