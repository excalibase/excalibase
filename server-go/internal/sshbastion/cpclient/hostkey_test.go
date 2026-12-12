package cpclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"golang.org/x/crypto/ssh"
)

// pemArmor starts an OpenSSH key block, split so scanners do not take it for a key.
const pemArmor = "-----BEGIN OPENSSH " + "PRIVATE KEY-----"

// storedHostKey is the vault record the control plane stores (sshhostkey).
func storedHostKey(t *testing.T, private any) (map[string]string, ssh.PublicKey) {
	t.Helper()
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	public := signer.PublicKey()
	return map[string]string{
		"private_key": string(pem.EncodeToMemory(block)),
		"public_key":  strings.TrimSpace(string(ssh.MarshalAuthorizedKey(public))),
		"fingerprint": ssh.FingerprintSHA256(public),
	}, public
}

func newEd25519(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return private
}

func recordBody(t *testing.T, record map[string]string) string {
	t.Helper()
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestHostKeyPathIsTheVaultsOwn(t *testing.T) {
	if pathHostKey != "/api/vault/secrets/"+domain.SSHBastionHostKeyPath {
		t.Fatalf("host key path %q", pathHostKey)
	}
}

func TestHostKeyIsFetchedWithTheToken(t *testing.T) {
	cp, srv := newControlPlane(t)
	record, public := storedHostKey(t, newEd25519(t))
	cp.answer(pathHostKey, jsonAnswer(http.StatusOK, recordBody(t, record)))
	signer, err := newTestClient(t, srv, nil).HostKey(context.Background())
	if err != nil {
		t.Fatalf("HostKey: %v", err)
	}
	if !bytes.Equal(signer.PublicKey().Marshal(), public.Marshal()) {
		t.Fatal("served another key than the stored one")
	}
	if req := cp.last(t); req.method != http.MethodGet || req.auth != "Bearer "+testToken {
		t.Fatalf("sent %s auth %q", req.method, req.auth)
	}
}

func TestHostKeyRefusesAnUnusableRecord(t *testing.T) {
	ecdsaKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	good, _ := storedHostKey(t, newEd25519(t))
	other, _ := storedHostKey(t, newEd25519(t))
	notEd25519, _ := storedHostKey(t, ecdsaKey)
	with := func(field, value string) map[string]string {
		copied := map[string]string{}
		for k, v := range good {
			copied[k] = v
		}
		copied[field] = value
		return copied
	}
	cases := map[string]map[string]string{
		"not ed25519":     notEd25519,
		"no private key":  with("private_key", ""),
		"garbage key":     with("private_key", pemArmor+"\nnope\n"),
		"public mismatch": with("public_key", other["public_key"]),
		"print mismatch":  with("fingerprint", other["fingerprint"]),
		"no public key":   with("public_key", ""),
		"no fingerprint":  with("fingerprint", ""),
	}
	for name, record := range cases {
		t.Run(name, func(t *testing.T) {
			cp, srv := newControlPlane(t)
			cp.answer(pathHostKey, jsonAnswer(http.StatusOK, recordBody(t, record)))
			var logs bytes.Buffer
			_, err := newTestClient(t, srv, &logs).HostKey(context.Background())
			if err == nil {
				t.Fatal("an unusable host key was taken")
			}
			if strings.Contains(err.Error(), "PRIVATE KEY") || strings.Contains(logs.String(), "PRIVATE KEY") {
				t.Fatal("key material leaked into an error or a log")
			}
		})
	}
}

func TestHostKeyFetchFailsClosed(t *testing.T) {
	record, _ := storedHostKey(t, newEd25519(t))
	body := recordBody(t, record)
	assertFailsClosed(t, pathHostKey, body, maxHostKeyReply, func(c *Client) error {
		_, err := c.HostKey(context.Background())
		return err
	})
}

func TestFileTokenIsReadOnEveryCall(t *testing.T) {
	path := t.TempDir() + "/token"
	token := FileToken(path)
	if _, err := token(); err == nil {
		t.Fatal("a missing file gave a token")
	}
	writeTokenFile(t, path, "first\n")
	if got, err := token(); err != nil || got != "first" {
		t.Fatalf("token = %q, %v", got, err)
	}
	writeTokenFile(t, path, "second")
	if got, _ := token(); got != "second" {
		t.Fatalf("a rotated token was not picked up: %q", got)
	}
	writeTokenFile(t, path, strings.Repeat("t", maxTokenBytes+1))
	if _, err := token(); err == nil {
		t.Fatal("an oversized token file was read")
	}
}
