package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/appregistry"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/imagedigest"
)

const (
	ownHost  = "registry.excalibase.internal"
	ownRealm = "http://10.0.0.10/internal/registry/token" // an example: a private address that is not the registry's
)

type onePullGeneration struct{}

func (onePullGeneration) PullGeneration(string) (int, error) { return 0, nil }

// tokenRegistry is our registry with tokens on: every request needs a token signed for
// the repository, and a request without one is told to fetch it at the realm.
type tokenRegistry struct {
	public ed25519.PublicKey
	blobs  map[string][]byte
	types  map[string]string
	top    string
	asked  atomic.Int32
}

func (z *tokenRegistry) add(mediaType, body string) string {
	sum := sha256.Sum256([]byte(body))
	digest := "sha256:" + hex.EncodeToString(sum[:])
	z.blobs[digest], z.types[digest] = []byte(body), mediaType
	return digest
}

func (z *tokenRegistry) allows(header, repository string) bool {
	var claims struct {
		jwt.RegisteredClaims
		Access []appregistry.Grant `json:"access"`
	}
	_, err := jwt.ParseWithClaims(strings.TrimPrefix(header, "Bearer "), &claims,
		func(*jwt.Token) (any, error) { return z.public, nil }, jwt.WithAudience(ownHost))
	return err == nil && len(claims.Access) == 1 && claims.Access[0].Name == repository &&
		slices.Equal(claims.Access[0].Actions, []string{"pull"})
}

func (z *tokenRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	z.asked.Add(1)
	repository, reference, found := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/"), "/manifests/")
	if !found {
		repository, reference, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, "/v2/"), "/blobs/")
	}
	if !z.allows(r.Header.Get("Authorization"), repository) {
		w.Header().Set("Www-Authenticate", `Bearer realm="`+ownRealm+`",service="`+ownHost+`",scope="repository:`+repository+`:pull"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	body, ok := z.blobs[reference]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", z.types[reference])
	w.Header().Set("Docker-Content-Digest", reference)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}

func newTokenRegistry(public ed25519.PublicKey) *tokenRegistry {
	z := &tokenRegistry{public: public, blobs: map[string][]byte{}, types: map[string]string{}}
	config := z.add("application/vnd.oci.image.config.v1+json", `{"config":{"Volumes":{"/data":{}}}}`)
	z.top = z.add("application/vnd.oci.image.manifest.v1+json",
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"`+
			config+`","size":`+strconv.Itoa(len(z.blobs[config]))+`},"layers":[]}`)
	return z
}

func ownRegistry(t *testing.T) (*appregistry.Internal, ed25519.PublicKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := appregistry.NewIssuer(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), ownHost)
	if err != nil {
		t.Fatal(err)
	}
	guard, err := appregistry.NewInternal(ownHost, nil)
	if err != nil {
		t.Fatal(err)
	}
	return guard.Issuing(issuer, onePullGeneration{}), public
}

// ownResolver is the resolver as main wires it, with our registry served by handler at its in-cluster URL.
func ownResolver(t *testing.T, handler func(ed25519.PublicKey) http.Handler) *imagedigest.Resolver {
	t.Helper()
	internal, public := ownRegistry(t)
	server := httptest.NewServer(handler(public))
	t.Cleanup(server.Close)
	cfg := config.AppConfig{AppRegistry: config.AppRegistryConfig{Host: ownHost, URL: server.URL}}
	return imagedigest.NewResolverWithRoutes(nil, imageRegistryRoutes(cfg, internal))
}

func projectCred(project string) *apphost.RegistryCredential {
	return &apphost.RegistryCredential{Username: project, Password: "derived"}
}

// EXC-1386: the token address is a private one other than the registry's own, which the registry
// library refuses; we sign the token ourselves, so the realm is never asked.
func TestVolumesAreReadFromOurRegistryWhoseTokenAddressIsPrivate(t *testing.T) {
	var zot *tokenRegistry
	resolver := ownResolver(t, func(k ed25519.PublicKey) http.Handler { zot = newTokenRegistry(k); return zot })

	got, digest, err := resolver.Volumes(context.Background(), ownHost+"/proj-a/web@"+zot.top, projectCred("proj-a"))
	if err != nil || !slices.Equal(got.Volumes, []string{"/data"}) || digest != zot.top {
		t.Fatalf("volumes %v digest %q (%v), want /data of %s", got, digest, err, zot.top)
	}
}

func TestAnotherProjectsImageIsNotReadFromOurRegistry(t *testing.T) {
	var zot *tokenRegistry
	resolver := ownResolver(t, func(k ed25519.PublicKey) http.Handler { zot = newTokenRegistry(k); return zot })

	for name, cred := range map[string]*apphost.RegistryCredential{"another project": projectCred("proj-b"), "no credential": nil} {
		_, _, err := resolver.Volumes(context.Background(), ownHost+"/proj-a/web@"+zot.top, cred)
		if !errors.Is(err, imagedigest.ErrDenied) {
			t.Errorf("%s: %v, want ErrDenied", name, err)
		}
	}
	if zot.asked.Load() != 0 {
		t.Fatalf("the registry was asked %d times for an image that is not the project's", zot.asked.Load())
	}
}

func TestOurRegistryThatFailsSaysSo(t *testing.T) {
	answer := func(status int) func(ed25519.PublicKey) http.Handler {
		return func(ed25519.PublicKey) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Www-Authenticate", `Bearer realm="`+ownRealm+`"`)
				w.Header().Set("Location", "http://169.254.169.254/")
				w.WriteHeader(status)
			})
		}
	}
	hang := func(ed25519.PublicKey) http.Handler {
		return http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	}
	// The manifest arrives, and the connection is cut inside the config.
	cut := func(public ed25519.PublicKey) http.Handler {
		zot := newTokenRegistry(public)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.Contains(r.URL.Path, "/blobs/") {
				zot.ServeHTTP(w, r)
				return
			}
			w.Header().Set("Content-Length", "1000")
			_, _ = w.Write([]byte("{"))
			panic(http.ErrAbortHandler)
		})
	}
	cases := map[string]struct {
		handler func(ed25519.PublicKey) http.Handler
		want    error
	}{
		"refuses our token": {answer(http.StatusUnauthorized), imagedigest.ErrDenied},
		"gone":              {answer(http.StatusNotFound), imagedigest.ErrNotFound},
		"error":             {answer(http.StatusInternalServerError), imagedigest.ErrUnavailable},
		"redirects":         {answer(http.StatusTemporaryRedirect), imagedigest.ErrUnavailable},
		"hangs":             {hang, imagedigest.ErrUnavailable},
		"dies halfway":      {cut, imagedigest.ErrUnavailable},
	}
	image := ownHost + "/proj-a/web@sha256:" + strings.Repeat("a", 64)
	for name, tc := range cases {
		image := image
		if name == "dies halfway" {
			image = ownHost + "/proj-a/web@" + newTokenRegistry(nil).top
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _, err := ownResolver(t, tc.handler).Volumes(ctx, image, projectCred("proj-a"))
		cancel()
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
}

func TestTwoProjectsReadTheirOwnImagesAtTheSameMoment(t *testing.T) {
	var zot *tokenRegistry
	resolver := ownResolver(t, func(k ed25519.PublicKey) http.Handler { zot = newTokenRegistry(k); return zot })

	var wg sync.WaitGroup
	for i := range 40 {
		project := []string{"proj-a", "proj-b"}[i%2]
		wg.Go(func() {
			if _, _, err := resolver.Volumes(context.Background(), ownHost+"/"+project+"/web@"+zot.top, projectCred(project)); err != nil {
				t.Errorf("%s: %v", project, err)
			}
		})
	}
	wg.Wait()
}
