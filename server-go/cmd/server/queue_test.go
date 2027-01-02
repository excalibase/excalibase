package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

type vaultSays struct {
	sealed bool
	hangs  chan struct{}
}

func (v vaultSays) Sealed() bool {
	if v.hangs != nil {
		<-v.hangs
	}
	return v.sealed
}

// A failure is ours only when a service of ours is away: one that says "no" or "not found" has answered.
func TestEachServiceOfOursIsAsked(t *testing.T) {
	ask := func(name string, question func(context.Context) error, answers bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		began := time.Now()
		if err := question(ctx); (err == nil) != answers {
			t.Errorf("%s: %v", name, err)
		}
		if time.Since(began) > 5*time.Second {
			t.Errorf("%s: did not end with its limit", name)
		}
	}
	what := schema.GroupResource{Resource: "namespaces"}
	for name, c := range map[string]struct {
		err     error
		answers bool
	}{
		"there": {nil, true}, "not found": {apierrors.NewNotFound(what, "default"), true}, "forbidden": {apierrors.NewForbidden(what, "default", nil), true},
		"too busy": {apierrors.NewTooManyRequests("later", 1), false}, "broken": {apierrors.NewInternalError(errors.New("etcd")), false},
		"no line": {errors.New("dial tcp: connection refused"), false},
	} {
		cluster := fake.NewSimpleClientset()
		cluster.PrependReactor("get", "namespaces", func(clienttesting.Action) (bool, runtime.Object, error) { return true, &corev1.Namespace{}, c.err })
		ask("cluster "+name, clusterAnswers(cluster), c.answers)
	}
	hangs := make(chan struct{})
	defer close(hangs)
	ask("vault open", vaultAnswers(vaultSays{}), true)
	ask("vault sealed", vaultAnswers(vaultSays{sealed: true}), false)
	ask("vault silent", vaultAnswers(vaultSays{hangs: hangs}), false)

	code := http.StatusOK
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("max-keys") != "1" {
			t.Errorf("asked for more than one key: %s", r.URL)
		}
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`<ListBucketResult></ListBucketResult>`))
	}))
	defer store.Close()
	target := func(configured bool) func() (*domain.S3Credentials, bool) {
		return func() (*domain.S3Credentials, bool) {
			return &domain.S3Credentials{AccessKeyID: "a", SecretAccessKey: "b", Bucket: "b", Region: "auto", Endpoint: store.URL}, configured
		}
	}
	open := service.AWSObjectDeleterFactory(true)
	ask("storage there", backupStoreAnswers(target(true), open), true)
	ask("no storage configured", backupStoreAnswers(target(false), open), true)
	code = http.StatusServiceUnavailable
	ask("storage away", backupStoreAnswers(target(true), open), false)
}

// productFiles are the texts of a folder's files, without its tests.
func productFiles(pattern string) (texts []string) {
	files, _ := filepath.Glob(pattern)
	for _, file := range files {
		if body, err := os.ReadFile(file); err == nil && !strings.HasSuffix(file, "_test.go") {
			texts = append(texts, string(body))
		}
	}
	return texts
}

// anOlderField is a line that gives a struct the field Older of the gate's type.
var anOlderField = regexp.MustCompile(`(?m)^\s*Older\s+RemovalGate\s*$`)

// Whoever removes by our rows has the gate: a constructor of the service package with a field Older is given it here.
func TestEverySweepIsGivenTheGate(t *testing.T) {
	all := strings.Join(productFiles("*.go"), "")
	given := strings.Count(all, "removalGateOf(") - 1 + strings.Count(all, "Older: gate.Older")
	fields := len(anOlderField.FindAllString(strings.Join(productFiles("../../internal/service/*.go"), "\n"), -1))
	// and the backup service, the check of containers and the provisioning service, by their setters
	if given != fields+2 || strings.Count(all, "SetRemovalGate(") != 3 {
		t.Errorf("%d fields named Older, given %d times, %d setters called", fields, given, strings.Count(all, "SetRemovalGate("))
	}
	svc := &service.ProvisioningService{}
	svc.SetRemovalGate(func(context.Context) (bool, error) { return true, nil })
	if removalGateOf(svc) == nil {
		t.Error("the provisioning service hands out no gate")
	}
}
