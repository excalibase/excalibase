package appregistry

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"testing"

	"github.com/golang-jwt/jwt/v5"
)

// EXC-1386: provisioning signs its own pull token, for the project's own repositories and nothing else.
func TestPullTokenIsForTheProjectsOwnRepositoryOnly(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(private)
	issuer, err := NewIssuer(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), "registry.example.com")
	if err != nil {
		t.Fatal(err)
	}
	guard, _ := NewInternal("registry.example.com", nil)
	issuing := guard.Issuing(issuer, NewGenerations(nil))

	token, err := issuing.PullToken("proj-a", "proj-a/web")
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		jwt.RegisteredClaims
		Access []Grant `json:"access"`
	}
	if _, err := jwt.ParseWithClaims(token, &claims, func(*jwt.Token) (any, error) { return public, nil }); err != nil {
		t.Fatal(err)
	}
	if len(claims.Access) != 1 || claims.Access[0].Name != "proj-a/web" || len(claims.Access[0].Actions) != 1 || claims.Access[0].Actions[0] != "pull" {
		t.Fatalf("access %+v, want pull on proj-a/web alone", claims.Access)
	}
	if left := claims.ExpiresAt.Sub(claims.IssuedAt.Time); left > pullTokenTTL+clockSkew {
		t.Fatalf("the token lives %s", left)
	}
	for _, repository := range []string{"proj-b/web", "proj-a", "", "proj-a/web/x", "proj-a/../proj-b", "proj-a/web:push"} {
		if token, err := issuing.PullToken("proj-a", repository); err == nil {
			t.Errorf("a token %q was signed for %q", token, repository)
		}
	}
	if _, err := guard.PullToken("proj-a", "proj-a/web"); err == nil {
		t.Error("a registry that only guards signed a token")
	}
}
