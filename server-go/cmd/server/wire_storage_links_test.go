package main

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

func TestStorageLinkOriginFollowsThePublicOrigin(t *testing.T) {
	for name, tc := range map[string]struct{ public, base, want string }{
		"single host with a moved port": {"https://api.example.com:8443/storage/v1/public-origin", "https://api.example.com", "https://api.example.com:8443"},
		"public origin, slash":          {"https://api.example.com/storage/v1/public-origin/", "https://other.example.com", "https://api.example.com"},
		"hosted, no public origin":      {"", "https://api.example.com", "https://api.example.com"},
		"a CDN in front of the store":   {"https://cdn.example.com", "https://api.example.com", "https://api.example.com"},
	} {
		got := storageLinkOrigin(config.AppConfig{StoragePublicURL: tc.public, PublicBaseURL: tc.base})
		if got != tc.want {
			t.Errorf("%s: got %q want %q", name, got, tc.want)
		}
	}
}

func TestStorageLinkSignerNeverUsesTheStoreAddress(t *testing.T) {
	cfg := config.AppConfig{PublicBaseURL: "https://api.example.com"}
	cfg.FileStorage.Endpoint = "https://acct123.r2.cloudflarestorage.com"
	cfg.FileStorage.Bucket = "platform-bucket"
	cfg.FileStorage.SecretAccessKey = "secret-secret-secret-secret"
	signer, err := newStorageLinkSigner(cfg)
	if err != nil {
		t.Fatal(err)
	}
	link := signer.PublicLink("proj1", "media", "a.png")
	for _, forbidden := range []string{"r2.cloudflarestorage.com", "acct123", "platform-bucket", "bkt_"} {
		if strings.Contains(link, forbidden) {
			t.Fatalf("link shows %q: %s", forbidden, link)
		}
	}
}

func TestStorageLinkSignerKeyDependsOnTheStoreSecret(t *testing.T) {
	a := config.AppConfig{PublicBaseURL: "https://api.example.com"}
	a.FileStorage.SecretAccessKey = "secret-one-secret-one-secret-one"
	b := a
	b.FileStorage.SecretAccessKey = "secret-two-secret-two-secret-two"
	sa, _ := newStorageLinkSigner(a)
	sb, _ := newStorageLinkSigner(b)
	link, _ := sa.DownloadLink("p", "b", "bkt_1", "k", false, 60e9)
	_ = link
	if sa.SealID("p", "x") == sb.SealID("p", "x") {
		t.Fatal("sealed ids repeat")
	}
	if _, err := sb.OpenID("p", sa.SealID("p", "x")); err == nil {
		t.Fatal("a signer with another secret opened the id")
	}
}
