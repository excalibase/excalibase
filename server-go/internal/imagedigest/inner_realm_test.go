package imagedigest

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type signsAnything struct{ calls atomic.Int32 }

func (s *signsAnything) PullToken(string, string) (string, error) {
	s.calls.Add(1)
	return "our-token", nil
}

// customerRegistry answers every request with a challenge naming realm, and fails the test if our
// token ever reaches it. The resolver reaches it as registry.example by name, as a public one is.
func customerRegistry(t *testing.T, realm string, tokens PullTokens) *Resolver {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow-token":
			<-r.Context().Done()
			return
		case "/broken-token":
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if strings.Contains(r.Header.Get("Authorization"), "our-token") {
			t.Error("our token was sent to a customer's registry")
		}
		w.Header().Set("Www-Authenticate", `Bearer realm="`+realm+`",service="s"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	guarded := &net.Dialer{Control: refuseInternalOrDenied(nil)}
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		if address == "registry.example:80" {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		}
		return guarded.DialContext(ctx, network, address)
	}}}
	resolver := NewResolverWithRoutes(nil, []RegistryRoute{{Name: "ours.test", Endpoint: "127.0.0.1:1", PlainHTTP: true, Tokens: tokens}})
	resolver.client, resolver.plainHTTP = client, true
	return resolver
}

// EXC-1386: what is allowed for our own registry stays refused for every other one.
func TestACustomerRegistryCannotSendUsToAnInnerTokenAddress(t *testing.T) {
	var reached atomic.Int32
	inner := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	t.Cleanup(inner.Close)
	_, port, _ := net.SplitHostPort(inner.Listener.Addr().String())
	for name, realm := range map[string]string{
		"the chart's token address":          "http://10.43.0.51/internal/registry/token",
		"the metadata address":               "http://169.254.169.254/latest/meta-data/",
		"a name resolving to an inner place": "http://localhost:" + port + "/token",
	} {
		tokens := &signsAnything{}
		resolver := customerRegistry(t, realm, tokens)
		_, resolveErr := resolver.Resolve(context.Background(), "registry.example/acme/web:v1", nil)
		_, _, volumesErr := resolver.Volumes(context.Background(), "registry.example/acme/web:v1", nil)
		for _, err := range []error{resolveErr, volumesErr} {
			if !errors.Is(err, ErrUnavailable) && !errors.Is(err, ErrNotPublic) {
				t.Errorf("%s: %v, want it refused", name, err)
			}
		}
		if tokens.calls.Load() != 0 {
			t.Errorf("%s: a token of ours was signed for a customer's registry", name)
		}
	}
	if reached.Load() != 0 {
		t.Fatalf("the inner server was reached %d times", reached.Load())
	}
}

func TestACustomerRegistrysTokenServiceThatFailsOrHangsIsGivenUpOn(t *testing.T) {
	for _, realm := range []string{"http://registry.example/broken-token", "http://registry.example/slow-token"} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_, err := customerRegistry(t, realm, nil).Resolve(ctx, "registry.example/acme/web:v1", nil)
		cancel()
		if !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v, want ErrUnavailable", realm, err)
		}
	}
}
