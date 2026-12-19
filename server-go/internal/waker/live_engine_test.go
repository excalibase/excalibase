//go:build live

package waker_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/warmpool"
)

// The engine reaches a serverless database on its own Service, past the waker. This runs the real engine as a
// pod next to the live rig: it sleeps the database with the engine's pool open and idle, calls GraphQL and REST
// while it sleeps, and measures how long until the API answers 200. Extra settings:
//
//	WAKER_ENGINE_IMAGE=<engine image>   (imported into the cluster)
//
// The control plane's vault, permission and wake routes are served by this process, as the live rig's.
const (
	enginePod  = "engine"
	engineRole = "app"
	engineHTTP = "http://localhost:10000"
	jwksPath   = "/.well-known/jwks.json"
)

type engineRoutes struct {
	r    *liveRig
	wake *handler.ProjectWakeHandler
}

func (e *engineRoutes) mount(router chi.Router, wake *warmpool.WakeService) {
	wait := 10 * time.Second
	if v := os.Getenv("WAKER_ENGINE_WAKE_WAIT"); v != "" {
		wait, _ = time.ParseDuration(v)
	}
	wakeHandler, err := handler.NewProjectWakeHandler(wake, wait)
	if err != nil {
		panic(err)
	}
	e.wake = wakeHandler
	router.Post("/api/provision/{projectId}/wake", func(w http.ResponseWriter, req *http.Request) {
		started := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		e.wake.Wake(rec, req)
		e.r.wakeLog = append(e.r.wakeLog, fmt.Sprintf("POST /wake answered %d after %d ms (wait bound %s)", rec.status, time.Since(started).Milliseconds(), wait))
	})
	router.Get("/api/vault/secrets/projects/{projectId}/credentials/excalibase_app", func(w http.ResponseWriter, req *http.Request) {
		writeJSON(w, map[string]string{
			"host": liveCluster + "-rw." + liveNS + ".svc.cluster.local", "port": "5432", "database": "app",
			"username": engineRole, "password": e.r.password,
		})
	})
	router.Get("/api/provision/{projectId}/permissions/", func(w http.ResponseWriter, req *http.Request) {
		everything := `"select":{"filter":{},"columns":"*","allowAggregations":true},"insert":{"check":{},"columns":"*","set":{}},"update":{"filter":{},"check":{},"columns":"*","set":{}},"delete":{"filter":{}}`
		fmt.Fprintf(w, `{"projectId":%q,"version":1,"tables":[{"table":"public.items","role":"anon",%s}],"functions":[],"functionPermissions":[]}`,
			chi.URLParam(req, "projectId"), everything)
	})
	router.Get(jwksPath, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, jwks()) })
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// jwks is a key set the engine can load; the calls here are anonymous, so no token is ever signed with it.
func jwks() map[string]any {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	enc := base64.RawURLEncoding.EncodeToString
	pad := func(b []byte) []byte { return append(make([]byte, 32-len(b)), b...) }
	return map[string]any{"keys": []map[string]string{{
		"kty": "EC", "crv": "P-256", "kid": "rig", "use": "sig", "alg": "ES256",
		"x": enc(pad(key.X.Bytes())), "y": enc(pad(key.Y.Bytes())),
	}}}
}

func TestLiveEngineWakesASleepingDatabase(t *testing.T) {
	image := os.Getenv("WAKER_ENGINE_IMAGE")
	if image == "" {
		t.Skip("WAKER_ENGINE_IMAGE is not set")
	}
	rig := &liveRig{admin: liveClient(t, "WAKER_ADMIN_KUBECONFIG"), pool: liveClient(t, "WAKER_POOL_KUBECONFIG"), routes: newMemRoutes(), plaintext: true, queryStats: true}
	routes := &engineRoutes{r: rig}
	rig.extra = routes.mount
	ctx := context.Background()
	rig.createDatabase(t, ctx)
	rig.buildControlPlane(t, ctx)
	rig.startWakerPod(t, ctx)
	for _, database := range []string{"postgres", "app"} {
		if _, err := rig.admin.ExecInPod(ctx, liveNS, livePod, "postgres", []string{"psql", "-U", "postgres", "-d", database, "-c", "CREATE EXTENSION IF NOT EXISTS pg_stat_statements"}); err != nil {
			t.Fatal(err)
		}
	}
	rig.psqlAdmin(t, ctx, "CREATE TABLE t(id int); CREATE TABLE items(id int); INSERT INTO items SELECT generate_series(1, 1000)")
	if _, err := rig.admin.ExecInPod(ctx, liveNS, livePod, "postgres", []string{"psql", "-U", "postgres", "-d", "app", "-c", "GRANT ALL ON items TO app"}); err != nil {
		t.Fatal(err)
	}
	rig.startEngine(t, ctx, image)

	// 1. Awake: the first request opens the engine's pool.
	for _, call := range []engineCall{graphqlCall, restCall} {
		first := rig.engineCall(t, ctx, call)
		t.Logf("PROOF awake %s: HTTP %d in %d ms, %s", call.name, first.status, first.ms, truncate(first.body, 60))
		if !first.served() {
			t.Fatalf("awake %s answered %d: %s", call.name, first.status, first.body)
		}
	}

	// 2. The engine's pool stays open and idle (its pings and session SETs are all it does): the database must still go to sleep.
	rig.sleepWhenIdle(t, ctx)

	t.Cleanup(func() {
		for _, line := range rig.wakeLog {
			t.Logf("PROOF provisioning: %s", line)
		}
	})
	if os.Getenv("WAKER_BASELINE") != "" {
		rig.expectNeverWoken(t, ctx, graphqlCall, time.Minute)
		return
	}
	// 3. Asleep: each surface, then the second call.
	for _, call := range []engineCall{graphqlCall, restCall} {
		woke := rig.callUntilServed(t, ctx, call)
		second := rig.engineCall(t, ctx, call)
		t.Logf("PROOF %s second call after the wake: HTTP %d in %d ms", call.name, second.status, second.ms)
		if !second.served() {
			t.Fatalf("second %s call answered %d: %s", call.name, second.status, second.body)
		}
		_ = woke
		if call.name == graphqlCall.name {
			rig.afterEngineWake(t, ctx)
			rig.sleepWhenIdle(t, ctx)
		}
	}
}

type engineCall struct {
	name, path, body string
}

var (
	graphqlCall = engineCall{name: "GraphQL", path: "/" + liveProject + "/graphql", body: `{"query":"{ publicItems(limit: 5) { id } }"}`}
	restCall    = engineCall{name: "REST", path: "/" + liveProject + "/api/v1/items?limit=5"}
)

// served reports whether the answer carries rows from the database, not just a 200.
func (a engineAnswer) served() bool {
	return a.status == 200 && strings.Contains(a.body, `"id"`) && !strings.Contains(a.body, `"errors"`)
}

type engineAnswer struct {
	status     int
	retryAfter string
	ms         int64
	body       string
}

// engineCall calls the engine from inside its own pod and times it.
func (r *liveRig) engineCall(t *testing.T, ctx context.Context, call engineCall) engineAnswer {
	t.Helper()
	method, data := "GET", ""
	if call.body != "" {
		method, data = "POST", fmt.Sprintf(" -H 'Content-Type: application/json' -d '%s'", call.body)
	}
	script := fmt.Sprintf(`curl -s -m 100 -o /tmp/body -D /tmp/head -w '%%{http_code} %%{time_total}' -X %s %s%s%s; echo; grep -i '^retry-after' /tmp/head | tr -d '\r' ; echo; head -c 300 /tmp/body`,
		method, engineHTTP, call.path, data)
	out, err := r.admin.ExecInPod(ctx, platformNS, enginePod, "engine", []string{"sh", "-c", script})
	if err != nil {
		t.Fatalf("engine call: %v: %s", err, out)
	}
	lines := strings.SplitN(strings.TrimSpace(out), "\n", 3)
	fields := strings.Fields(lines[0])
	status, _ := strconv.Atoi(fields[0])
	seconds, _ := strconv.ParseFloat(fields[1], 64)
	answer := engineAnswer{status: status, ms: int64(seconds * 1000)}
	if len(lines) > 1 {
		answer.retryAfter = strings.TrimSpace(strings.TrimPrefix(strings.ToLower(lines[1]), "retry-after:"))
	}
	if len(lines) > 2 {
		answer.body = strings.TrimSpace(lines[2])
	}
	return answer
}

// callUntilServed calls as a client would, following Retry-After, and returns how long the API took to answer 200.
func (r *liveRig) callUntilServed(t *testing.T, ctx context.Context, call engineCall) time.Duration {
	t.Helper()
	started := time.Now()
	for attempt := 1; time.Since(started) < 3*time.Minute; attempt++ {
		answer := r.engineCall(t, ctx, call)
		t.Logf("PROOF asleep %s attempt %d at +%d ms: HTTP %d (took %d ms) Retry-After=%q %s", call.name, attempt,
			time.Since(started).Milliseconds(), answer.status, answer.ms, answer.retryAfter, truncate(answer.body, 110))
		if answer.served() {
			took := time.Since(started)
			t.Logf("PROOF %s: asleep database served after %d ms (%d attempts)", call.name, took.Milliseconds(), attempt)
			return took
		}
		if answer.status == 200 || answer.status != 503 || answer.retryAfter == "" {
			t.Fatalf("a sleeping database answered %d without a Retry-After: %s", answer.status, answer.body)
		}
		wait, _ := strconv.Atoi(answer.retryAfter)
		time.Sleep(time.Duration(wait) * time.Second)
	}
	t.Fatalf("%s was never served", call.name)
	return 0
}

// expectNeverWoken is the engine without the fix: it calls for a while and the database stays asleep.
func (r *liveRig) expectNeverWoken(t *testing.T, ctx context.Context, call engineCall, window time.Duration) {
	t.Helper()
	started := time.Now()
	for attempt := 1; time.Since(started) < window; attempt++ {
		answer := r.engineCall(t, ctx, call)
		t.Logf("PROOF baseline asleep %s attempt %d at +%d ms: HTTP %d (took %d ms) Retry-After=%q %s", call.name, attempt,
			time.Since(started).Milliseconds(), answer.status, answer.ms, answer.retryAfter, truncate(answer.body, 100))
		if answer.served() {
			t.Fatalf("the engine without the fix was served")
		}
		time.Sleep(3 * time.Second)
	}
	route, err := r.routes.WakerRouteOf(ctx, liveProject)
	if err != nil || route.State != storage.WakerRouteAsleep {
		t.Fatalf("the database is not asleep after %s of engine calls: %+v, %v", window, route, err)
	}
	t.Logf("PROOF baseline: %s of engine calls, never served, the database is still %s", window, route.State)
}

func ptr(s string) *string { return &s }

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// afterEngineWake: the port is the database's again and the next pass drops the route.
func (r *liveRig) afterEngineWake(t *testing.T, ctx context.Context) {
	t.Helper()
	r.sleep.Pass(ctx)
}

func (r *liveRig) startEngine(t *testing.T, ctx context.Context, image string) {
	t.Helper()
	// The engine's JVM cannot resolve host.k3d.internal here: it is given the address.
	cp := os.Getenv("WAKER_ENGINE_CONTROL_PLANE_URL")
	if cp == "" {
		cp = os.Getenv("WAKER_CONTROL_PLANE_URL")
	}
	env := map[string]string{
		"APP_DATABASE_TYPE": "postgres", "MANAGEMENT_HEALTH_DB_ENABLED": "false", "APP_TENANT_DB_SSLMODE": "disable",
		"APP_SECURITY_JWT_ENABLED": "true", "APP_SECURITY_AUTH_JWKS_URL": cp + jwksPath,
		"APP_SECURITY_MULTI_TENANT_PROVISIONING_URL": cp + "/api", "APP_SECURITY_MULTI_TENANT_PROVISIONING_PAT": "rig-token",
		"APP_SECURITY_RLS_POLICY_URL": cp + "/api", "APP_SECURITY_RLS_POLICY_PAT": "rig-token", "APP_CORS_PROVISIONING_URL": cp + "/api",
		"APP_NATS_ENABLED": "false",
	}
	var vars []corev1.EnvVar
	for name, value := range env {
		vars = append(vars, corev1.EnvVar{Name: name, Value: value})
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: enginePod, Namespace: platformNS, Labels: map[string]string{"app": "engine"}},
		Spec: corev1.PodSpec{
			// This host's resolver search list ("fpt") answers every name it is asked, which breaks a pod's search-first lookups.
			DNSConfig: &corev1.PodDNSConfig{Options: []corev1.PodDNSConfigOption{{Name: "ndots", Value: ptr("1")}}},
			Containers: []corev1.Container{{
				Name: "engine", Image: image, ImagePullPolicy: corev1.PullNever, Env: vars,
			}},
		},
	}
	if _, err := r.admin.Clientset().CoreV1().Pods(platformNS).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatalf("engine pod: %v", err)
	}
	waitFor(t, 5*time.Minute, "the engine answers", func() bool {
		out, err := r.admin.ExecInPod(ctx, platformNS, enginePod, "engine", []string{"sh", "-c", "curl -s -o /dev/null -w '%{http_code}' " + engineHTTP + "/" + liveProject + "/graphql -X POST -H 'Content-Type: application/json' -d '{\"query\":\"{ __typename }\"}'"})
		return err == nil && strings.TrimSpace(out) != "000" && strings.TrimSpace(out) != ""
	})
}
