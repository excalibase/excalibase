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
