package handler

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1375: the real token check behind the route. A token the cluster refused
// is told apart from a cluster that could not be asked.
func TestWakerRoutesTellARefusedTokenFromAnUnreachableCluster(t *testing.T) {
	const audience = "excalibase-waker"
	anotherAccount := authenticationv1.TokenReviewStatus{
		Authenticated: true, Audiences: []string{audience},
		User: authenticationv1.UserInfo{Username: "system:serviceaccount:org-a:excalibase-waker"},
	}
	for name, c := range map[string]struct {
		status authenticationv1.TokenReviewStatus
		err    error
		want   int
	}{
		"a forged token":            {want: http.StatusUnauthorized},
		"another account's token":   {status: anotherAccount, want: http.StatusUnauthorized},
		"the cluster cannot answer": {err: errors.New("connection refused"), want: http.StatusServiceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			clientset := fake.NewSimpleClientset()
			clientset.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
				review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview).DeepCopy()
				review.Status = c.status
				return true, review, c.err
			})
			tokens := k8s.NewWakerTokens(clientset, "excalibase", "excalibase-waker", audience, time.Minute)
			h, err := NewWakerHandler(tokens, &wakerRoutes{listening: map[string]string{}}, &wakeAnswers{})
			if err != nil {
				t.Fatal(err)
			}
			router := chi.NewRouter()
			h.Mount(router)
			if w := (wakerFixture{router: router}).call("/internal/waker/routes", "token-1", `{}`); w.Code != c.want {
				t.Errorf("got %d %s, want %d", w.Code, w.Body, c.want)
			}
		})
	}
}
