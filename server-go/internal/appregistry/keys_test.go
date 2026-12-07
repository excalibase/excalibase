package appregistry

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func keyPaths(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	return filepath.Join(dir, "key", "token.key"), filepath.Join(dir, "public", "token.pub")
}

func readPublic(t *testing.T, path string) *rsa.PublicKey {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PUBLIC KEY" {
		t.Fatalf("the public half is not a PUBLIC KEY PEM: %q", raw)
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	public, ok := parsed.(*rsa.PublicKey)
	if !ok {
		t.Fatalf("the public half is a %T", parsed)
	}
	return public
}

// EXC-677: a single host has no chart to make the registry's key, so the release image makes it.
func TestEnsureTokenKey_MakesAKeyTheIssuerSignsWith(t *testing.T) {
	keyPath, publicPath := keyPaths(t)
	if err := EnsureTokenKey(keyPath, publicPath); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := NewIssuer(raw, "registry.excalibase.internal")
	if err != nil {
		t.Fatalf("the issuer refuses the key: %v", err)
	}
	if !issuer.key.Public().(*rsa.PublicKey).Equal(readPublic(t, publicPath)) {
		t.Error("the public half is not the key's own")
	}
	for path, want := range map[string]os.FileMode{keyPath: 0o400, publicPath: 0o444} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s has mode %o, want %o", path, info.Mode().Perm(), want)
		}
	}
}

// A second start must not retire every project's pull credential by making a new key.
func TestEnsureTokenKey_KeepsTheKeyAndRestoresItsPublicHalf(t *testing.T) {
	keyPath, publicPath := keyPaths(t)
	if err := EnsureTokenKey(keyPath, publicPath); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(keyPath)
	want := readPublic(t, publicPath)
	if err := os.Remove(publicPath); err != nil {
		t.Fatal(err)
	}
	if err := EnsureTokenKey(keyPath, publicPath); err != nil {
		t.Fatal(err)
	}
	second, _ := os.ReadFile(keyPath)
	if !bytes.Equal(first, second) {
		t.Error("the second run made a new key")
	}
	if !want.Equal(readPublic(t, publicPath)) {
		t.Error("the restored public half is another key's")
	}
}

// A public half left from another key would make zot refuse every token: each run writes the key's own.
func TestEnsureTokenKey_ReplacesAPublicHalfOfAnotherKey(t *testing.T) {
	keyPath, publicPath := keyPaths(t)
	otherKey, otherPublic := keyPaths(t)
	if err := EnsureTokenKey(otherKey, otherPublic); err != nil {
		t.Fatal(err)
	}
	if err := EnsureTokenKey(keyPath, publicPath); err != nil {
		t.Fatal(err)
	}
	want := readPublic(t, publicPath)
	stale, _ := os.ReadFile(otherPublic)
	if err := os.Chmod(publicPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publicPath, stale, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := EnsureTokenKey(keyPath, publicPath); err != nil {
		t.Fatal(err)
	}
	if !want.Equal(readPublic(t, publicPath)) {
		t.Error("the stale public half was kept")
	}
}

func TestEnsureTokenKey_RefusesAFileThatIsNoKeyAndLeavesIt(t *testing.T) {
	keyPath, publicPath := keyPaths(t)
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("not a key"), 0o400); err != nil {
		t.Fatal(err)
	}
	err := EnsureTokenKey(keyPath, publicPath)
	if err == nil || !strings.Contains(err.Error(), keyPath) {
		t.Fatalf("err = %v", err)
	}
	left, _ := os.ReadFile(keyPath)
	if string(left) != "not a key" {
		t.Error("the unreadable key was overwritten")
	}
	if _, err := os.Stat(publicPath); err == nil {
		t.Error("a public half was written for a key that does not parse")
	}
}

// A key zot's tokens must not be signed with is refused where it is found, not at provisioning's next start.
func TestEnsureTokenKey_RefusesAKeyTooWeakToSignWith(t *testing.T) {
	keyPath, publicPath := keyPaths(t)
	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	raw := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(weak)})
	if err := os.WriteFile(keyPath, raw, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := EnsureTokenKey(keyPath, publicPath); err == nil || !strings.Contains(err.Error(), "2048") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(publicPath); err == nil {
		t.Error("a public half was written for a key the issuer refuses")
	}
}

// A key that cannot be written is an error that names it, and no half-made file is left beside it.
func TestEnsureTokenKey_SaysWhereItCouldNotWrite(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	publicIsDir := filepath.Join(dir, "public-is-a-directory")
	if err := os.Mkdir(publicIsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct{ key, public string }{
		"a directory under a file":          {filepath.Join(file, "key", "token.key"), filepath.Join(dir, "p1")},
		"a directory nobody can write":      {filepath.Join(locked, "token.key"), filepath.Join(dir, "p2")},
		"a public half that is a directory": {filepath.Join(dir, "k3", "token.key"), publicIsDir},
	}
	if os.Geteuid() == 0 {
		delete(cases, "a directory nobody can write")
	}
	for name, tc := range cases {
		if err := EnsureTokenKey(tc.key, tc.public); err == nil {
			t.Errorf("%s: no error", name)
		}
		entries, _ := os.ReadDir(filepath.Dir(tc.public))
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".new-") {
				t.Errorf("%s: %s left behind", name, entry.Name())
			}
		}
	}
}
