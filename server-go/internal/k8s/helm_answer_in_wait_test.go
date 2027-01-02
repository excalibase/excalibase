package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
)

// newAnsweringCluster answers the first bad questions about the part, once it was told to go, with code.
func newAnsweringCluster(t *testing.T, code int, bad int64) *helmCluster {
	t.Helper()
	h := newHelmCluster(t)
	var left atomic.Int64
	left.Store(bad)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		told := h.deletes > 0
		h.mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == partPath && told && left.Add(-1) >= 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
				Status: metav1.StatusFailure, Message: "asked at a bad moment", Code: int32(code)})
			return
		}
		if r.Method == http.MethodPut { // Helm writes its record in the cluster's own format, not as JSON
			body, _ := io.ReadAll(r.Body)
			secret, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, nil)
			if err == nil {
				_, err = h.secrets.Update(r.Context(), secret.(*corev1.Secret), metav1.UpdateOptions{})
			}
			if apierrors.IsNotFound(err) { // another server has removed the release meanwhile
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(err.(*apierrors.StatusError).ErrStatus)
				return
			}
			if err != nil {
				t.Errorf("write the record: %v", err)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(corev1.Secret{TypeMeta: metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"}})
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)
	content := fmt.Sprintf(`{"apiVersion":"v1","kind":"Config","current-context":"c",
"clusters":[{"name":"c","cluster":{"server":%q}}],"users":[{"name":"c","user":{}}],
"contexts":[{"name":"c","context":{"cluster":"c","user":"c"}}]}`, api.URL)
	if err := os.WriteFile(filepath.Join(os.Getenv("KUBECACHEDIR"), "config"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

func answers(t *testing.T, each func(t *testing.T, code int)) {
	for _, code := range []int{http.StatusForbidden, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(code), func(t *testing.T) { each(t, code) })
	}
}

func TestHelmRemoval_AfterOneErrorInTheWaitTheNextTryStillFindsThePart(t *testing.T) {
	answers(t, func(t *testing.T, code int) {
		h := newAnsweringCluster(t, code, 1)
		h.set(func() { h.stays = true })
		first := h.remove(within(t, backInTime), t)
		if first == nil {
			t.Fatal("the first try says gone")
		}
		t.Logf("first try: %v", first)
		second := h.remove(within(t, 3*time.Second), t)
		t.Logf("second try, the part still stands: %v", second)
		if second == nil {
			t.Error("the second try says gone, and the part still stands")
		}
		h.wantLeft(t, 1)
		h.set(func() { h.stays, h.standing = false, false })
		if err := h.remove(within(t, backInTime), t); err != nil {
			t.Errorf("the part is gone now: %v", err)
		}
		h.wantLeft(t, 0)
	})
}

// An honest removal: the part went by itself meanwhile, and the next try ends it.
func TestHelmRemoval_AfterOneErrorThePartThatWentIsGoneAtTheNextTry(t *testing.T) {
	answers(t, func(t *testing.T, code int) {
		h := newAnsweringCluster(t, code, 1)
		if err := h.remove(within(t, backInTime), t); err == nil {
			t.Fatal("the first try did not see it gone")
		}
		for range 2 {
			if err := h.remove(within(t, backInTime), t); err != nil {
				t.Fatal(err)
			}
		}
		h.wantLeft(t, 0)
	})
}

// A cluster that answers with an error each time never makes us say gone, and the cure ends it.
func TestHelmRemoval_ErrorsThatGoOnNeverSayGone(t *testing.T) {
	answers(t, func(t *testing.T, code int) {
		h := newAnsweringCluster(t, code, 4)
		for try := range 4 {
			if err := h.remove(within(t, backInTime), t); err == nil {
				t.Fatalf("try %d says gone although nobody saw it", try+1)
			}
		}
		if err := h.remove(within(t, backInTime), t); err != nil {
			t.Fatal(err)
		}
		h.wantLeft(t, 0)
	})
}

// What is installed next finds the release "uninstalling" and removes it first, as after a try that ran out of time.
func TestHelmRemoval_TheKeptRecordSaysUninstalling(t *testing.T) {
	h := newAnsweringCluster(t, http.StatusServiceUnavailable, 1)
	_ = h.remove(within(t, backInTime), t)
	last, err := storage.Init(driver.NewSecrets(h.secrets)).Last(partRelease)
	if err != nil {
		t.Fatalf("no record is left: %v", err)
	}
	if last.Info.Status != release.StatusUninstalling || helmApplyStepFor(last.Info.Status, true) != helmReinstall {
		t.Errorf("status %s", last.Info.Status)
	}
}

// Two servers go on with a removal that an error ended: the part and its record go.
func TestHelmRemoval_TwoAtOnceAfterAnError(t *testing.T) {
	h := newAnsweringCluster(t, http.StatusServiceUnavailable, 1)
	_ = h.remove(within(t, backInTime), t)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- h.client.UninstallHelmChart(context.Background(), partNS, partRelease) }()
	}
	for range 2 {
		t.Logf("answer: %v", <-done) // the later one may find the record taken by the other
	}
	if err := h.remove(within(t, backInTime), t); err != nil || h.standing {
		t.Errorf("the part stands: %t, %v", h.standing, err)
	}
	h.wantLeft(t, 0)
}
