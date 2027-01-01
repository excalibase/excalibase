package imagedigest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

// signsFor signs only for project's own repositories, as the platform's token service does.
type signsFor string

func (project signsFor) PullToken(projectID, repository string) (string, error) {
	if projectID != string(project) || !strings.HasPrefix(repository, projectID+"/") {
		return "", errors.New("not the project's repository")
	}
	return "our-token", nil
}

// ourRegistry serves one image with a VOLUME to our-token, and sends every other caller to a private address.
type ourRegistry struct {
	documents map[string]string
	top       string
	asked     atomic.Int32
	passwords atomic.Int32
}

func newOurRegistry() *ourRegistry {
	z := &ourRegistry{documents: map[string]string{}}
	add := func(body string) string {
		sum := sha256.Sum256([]byte(body))
		digest := "sha256:" + hex.EncodeToString(sum[:])
		z.documents[digest] = body
		return digest
	}
	config := add(`{"config":{"Volumes":{"/data":{}}}}`)
	z.top = add(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":"` +
		config + `","size":` + strconv.Itoa(len(z.documents[config])) + `},"layers":[]}`)
	return z
}

func (z *ourRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	z.asked.Add(1)
	if _, _, basic := r.BasicAuth(); basic {
		z.passwords.Add(1)
	}
	if r.Header.Get("Authorization") != "Bearer our-token" {
		w.Header().Set("Www-Authenticate", `Bearer realm="http://10.0.0.10/token",service="s"`)
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	digest := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	body, found := z.documents[digest]
	if !found {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.oci.image.manifest.v1+json")
	w.Header().Set("Docker-Content-Digest", digest)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write([]byte(body))
}

func ourResolver(t *testing.T, handler http.Handler) *Resolver {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewResolverWithRoutes(nil, []RegistryRoute{{Name: "ours.test",
		Endpoint: strings.TrimPrefix(server.URL, "http://"), PlainHTTP: true, Tokens: signsFor("proj-a")}})
}

// EXC-1386: our own registry is read with the token we sign, whatever token address it names.
func TestOurOwnRegistryIsReadWithOurToken(t *testing.T) {
	registry := newOurRegistry()
	cred := &apphost.RegistryCredential{Username: "proj-a", Password: "derived"}
	volumes, digest, err := ourResolver(t, registry).Volumes(context.Background(), "ours.test/proj-a/web@"+registry.top, cred)
	if err != nil || digest != registry.top || !slices.Equal(volumes.Volumes, []string{"/data"}) {
		t.Fatalf("volumes %v digest %q (%v), want /data of %s", volumes, digest, err, registry.top)
	}
	if registry.passwords.Load() != 0 {
		t.Error("the project's password was sent to the registry")
	}
}

func TestOurOwnRegistryIsNotAskedForAnotherProjectsImage(t *testing.T) {
	registry := newOurRegistry()
	resolver := ourResolver(t, registry)
	for name, cred := range map[string]*apphost.RegistryCredential{
		"another project": {Username: "proj-b", Password: "derived"}, "no credential": nil,
	} {
		_, _, err := resolver.Volumes(context.Background(), "ours.test/proj-a/web@"+registry.top, cred)
		if !errors.Is(err, ErrDenied) {
			t.Errorf("%s: %v, want ErrDenied", name, err)
		}
	}
	if registry.asked.Load() != 0 {
		t.Errorf("the registry was asked %d times", registry.asked.Load())
	}
}

// A redirect would carry our token to wherever it points.
func TestOurTokenDoesNotFollowARedirect(t *testing.T) {
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	t.Cleanup(elsewhere.Close)
	registry := newOurRegistry()
	resolver := ourResolver(t, http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
	_, _, err := resolver.Volumes(context.Background(), "ours.test/proj-a/web@"+registry.top, &apphost.RegistryCredential{Username: "proj-a"})
	if !errors.Is(err, ErrUnavailable) || reached.Load() != 0 {
		t.Errorf("%v, reached %d times; want ErrUnavailable and never reached", err, reached.Load())
	}
}
