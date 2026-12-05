package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/handler"
)

// podServer serves body on addr (a loopback address of its own), standing in for one auth pod.
func podServer(t *testing.T, addr, body string) *httptest.Server {
	t.Helper()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", addr, err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
	srv.Listener = listener
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// pods starts one server per body on 127.0.0.N, all on one port, and returns the URL a Service would have
// and a resolver that answers with every pod address.
func pods(t *testing.T, bodies ...string) (string, func(context.Context, string) ([]string, error)) {
	t.Helper()
	first := podServer(t, "127.0.0.1:0", bodies[0])
	port := first.Listener.Addr().(*net.TCPAddr).Port
	addrs := []string{"127.0.0.1"}
	for i, body := range bodies[1:] {
		addr := "127.0.0." + strconv.Itoa(i+2)
		podServer(t, net.JoinHostPort(addr, strconv.Itoa(port)), body)
		addrs = append(addrs, addr)
	}
	return "http://auth.test:" + strconv.Itoa(port), func(context.Context, string) ([]string, error) { return addrs, nil }
}

func TestAuthServesKeyNeedsEveryPodToListTheKid(t *testing.T) {
	has := `{"keys":[{"kid":"k1"}]}`
	lacks := `{"keys":[{"kid":"excalibase-auth-key"}]}`
	client := &http.Client{Timeout: time.Second}
	ctx := context.Background()

	url, resolve := pods(t, has, has, has)
	if err := authServesKey(url, client, resolve)(ctx, "k1"); err != nil {
		t.Fatalf("all pods serve it: %v", err)
	}
	url, resolve = pods(t, has, has, lacks)
	if err := authServesKey(url, client, resolve)(ctx, "k1"); err == nil {
		t.Fatal("the last pod, still on the old version, must block the step: asking one connection repeatedly would miss it")
	}
	if err := authServesKey("", client, resolve)(ctx, "k1"); err == nil {
		t.Fatal("no auth URL must fail closed")
	}
	url, _ = pods(t, `not json`)
	noPods := func(context.Context, string) ([]string, error) { return nil, nil }
	if err := authServesKey(url, client, noPods)(ctx, "k1"); err == nil {
		t.Fatal("a name that resolves to no pod must fail closed")
	}
	failing := func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") }
	if err := authServesKey(url, client, failing)(ctx, "k1"); err == nil {
		t.Fatal("a failed lookup must fail closed")
	}
	if err := authServesKey(url, client, func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil })(ctx, "k1"); err == nil {
		t.Fatal("an unreadable answer must fail closed")
	}
}

func TestAuthPodKeysReportsEachPodsKidsAndErrors(t *testing.T) {
	url, resolve := pods(t, `{"keys":[{"kid":"k1"},{"kid":"k2"}]}`, `not json`)
	got := authPodKeys(url, &http.Client{Timeout: time.Second}, resolve)(context.Background())
	if len(got) != 2 {
		t.Fatalf("pods = %+v", got)
	}
	if !strings.HasPrefix(got[0].Pod, "127.0.0.1:") || len(got[0].Kids) != 2 || got[0].Error != "" {
		t.Errorf("first pod = %+v", got[0])
	}
	if !strings.HasPrefix(got[1].Pod, "127.0.0.2:") || got[1].Error == "" {
		t.Errorf("second pod = %+v", got[1])
	}
}

// The status page is read in Studio: a pod that cannot be asked is described in a fixed phrase, never with the
// URL, host or dial error that would name the cluster's insides.
func TestAuthPodErrorsAreFixedPhrasesWithNoNetworkDetail(t *testing.T) {
	client := &http.Client{Timeout: time.Second}
	ctx := context.Background()

	url, resolve := pods(t, `not json`)
	if got := authPodKeys(url, client, resolve)(ctx); len(got) != 1 || got[0].Error != "key set unreadable" {
		t.Errorf("an undecodable key set: %+v", got)
	}
	teapot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	t.Cleanup(teapot.Close)
	loopback := func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	if got := authPodKeys(teapot.URL, client, loopback)(ctx); len(got) != 1 || got[0].Error != "answered 503" {
		t.Errorf("a pod that answers 503: %+v", got)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()
	for name, got := range map[string][]handler.AuthPodKeys{
		"nothing listens": authPodKeys(closedURL, client, loopback)(ctx),
		"the name is unknown": authPodKeys("http://auth.internal.example:8080", client, func(context.Context, string) ([]string, error) {
			return nil, errors.New("lookup auth.internal.example on 10.0.0.2:53: no such host")
		})(ctx),
	} {
		if len(got) != 1 || got[0].Error != "unreachable" {
			t.Errorf("%s: %+v", name, got)
		}
	}
	bad := authPodKeys("::not a url", client, loopback)(ctx)
	if len(bad) != 1 || bad[0].Error != "auth address is not configured" || strings.Contains(bad[0].Pod, "not a url") {
		t.Errorf("a bad auth address: %+v", bad)
	}
	assertNoNetworkDetail(t, append(bad, authPodKeys(closedURL, client, loopback)(ctx)...))
}

// assertNoNetworkDetail fails for any pod whose error text carries a URL, an address or a dial or lookup error.
func assertNoNetworkDetail(t *testing.T, pods []handler.AuthPodKeys) {
	t.Helper()
	for _, pod := range pods {
		for _, detail := range []string{"http", "127.0.0.1", "dial", "lookup"} {
			if strings.Contains(pod.Error, detail) {
				t.Errorf("error text carries network detail %q: %q", detail, pod.Error)
			}
		}
	}
}
