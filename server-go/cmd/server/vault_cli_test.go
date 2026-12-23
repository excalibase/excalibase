package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

// fakeVaultAPI answers /api/vault/status and /api/vault/unseal the way the
// running server does, so the CLI is tested against its HTTP contract.
type fakeVaultAPI struct {
	sealed    bool
	gotToken  string
	gotShares []string
}

func (f *fakeVaultAPI) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/vault/status", func(w http.ResponseWriter, r *http.Request) {
		// Without a credential the server tells only the seal state.
		if r.Header.Get("Authorization") == "" {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"initialized": true, "sealed": f.sealed})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"initialized": true, "sealed": f.sealed, "threshold": 3, "progress": 1, "unsealProvider": "manual",
		})
	})
	mux.HandleFunc("/api/vault/unseal", func(w http.ResponseWriter, r *http.Request) {
		f.gotToken = r.Header.Get("Authorization")
		var body struct{ Share string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.gotShares = append(f.gotShares, body.Share)
		if body.Share != "the-key" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "invalid share"})
			return
		}
		f.sealed = false
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"sealed": false, "progress": 1, "threshold": 1})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func secretsFrom(values map[string]string) func(string) (string, error) {
	return func(prompt string) (string, error) {
		for key, value := range values {
			if strings.Contains(strings.ToLower(prompt), key) {
				return value, nil
			}
		}
		return "", errors.New("unexpected prompt " + prompt)
	}
}

func TestVaultCLI_UnsealSendsTheKeyWithTheAdminToken(t *testing.T) {
	api := &fakeVaultAPI{sealed: true}
	server := api.server(t)
	var out bytes.Buffer
	err := runVaultCLI([]string{"unseal", "--url", server.URL}, func(string) string { return "" }, &out,
		secretsFrom(map[string]string{"token": "excali_admin", "unseal key": "the-key"}))
	if err != nil {
		t.Fatalf("unseal: %v", err)
	}
	if api.gotToken != "Bearer excali_admin" {
		t.Errorf("Authorization = %q", api.gotToken)
	}
	if len(api.gotShares) != 1 || api.gotShares[0] != "the-key" {
		t.Errorf("shares sent = %v", api.gotShares)
	}
	if strings.Contains(out.String(), "the-key") || strings.Contains(out.String(), "excali_admin") {
		t.Errorf("output echoes a secret: %s", out.String())
	}
	if !strings.Contains(out.String(), "unsealed") {
		t.Errorf("output does not say the vault is unsealed: %s", out.String())
	}
}

func TestVaultCLI_TokenFromTheEnvironment(t *testing.T) {
	api := &fakeVaultAPI{sealed: true}
	server := api.server(t)
	env := map[string]string{"EXCALIBASE_TOKEN": "excali_env"}
	err := runVaultCLI([]string{"unseal", "--url", server.URL}, func(k string) string { return env[k] }, &bytes.Buffer{},
		secretsFrom(map[string]string{"unseal key": "the-key"}))
	if err != nil {
		t.Fatalf("unseal: %v", err)
	}
	if api.gotToken != "Bearer excali_env" {
		t.Errorf("Authorization = %q", api.gotToken)
	}
}

func TestVaultCLI_RefusedKeyIsAnError(t *testing.T) {
	api := &fakeVaultAPI{sealed: true}
	server := api.server(t)
	var out bytes.Buffer
	err := runVaultCLI([]string{"unseal", "--url", server.URL}, func(string) string { return "" }, &out,
		secretsFrom(map[string]string{"token": "excali_admin", "unseal key": "wrong-key"}))
	if err == nil || !strings.Contains(err.Error(), "invalid share") {
		t.Fatalf("err = %v, want the server's refusal", err)
	}
	if strings.Contains(err.Error(), "wrong-key") {
		t.Error("the error echoes the key")
	}
}

func TestVaultCLI_UnsealOnAnOpenVaultDoesNothing(t *testing.T) {
	api := &fakeVaultAPI{sealed: false}
	server := api.server(t)
	var out bytes.Buffer
	if err := runVaultCLI([]string{"unseal", "--url", server.URL}, func(string) string { return "" }, &out,
		secretsFrom(nil)); err != nil {
		t.Fatalf("unseal: %v", err)
	}
	if len(api.gotShares) != 0 || !strings.Contains(out.String(), "already unsealed") {
		t.Errorf("shares=%v out=%s", api.gotShares, out.String())
	}
}

func TestVaultCLI_Status(t *testing.T) {
	api := &fakeVaultAPI{sealed: true}
	server := api.server(t)
	var out bytes.Buffer
	env := map[string]string{"EXCALIBASE_TOKEN": "excali_env"}
	if err := runVaultCLI([]string{"status", "--url", server.URL}, func(k string) string { return env[k] }, &out, secretsFrom(nil)); err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, want := range []string{"sealed: true", "unseal provider: manual"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status output lacks %q: %s", want, out.String())
		}
	}
}

func TestVaultCLI_StatusWithoutATokenSaysWhatItCannotSeeInsteadOfZeros(t *testing.T) {
	server := (&fakeVaultAPI{sealed: true}).server(t)
	var out bytes.Buffer
	if err := runVaultCLI([]string{"status", "--url", server.URL}, func(string) string { return "" }, &out, secretsFrom(nil)); err != nil {
		t.Fatalf("status: %v", err)
	}
	if strings.Contains(out.String(), "0/0") || strings.Contains(out.String(), "provider: \n") {
		t.Errorf("status prints data it was not told: %s", out.String())
	}
	if !strings.Contains(out.String(), "EXCALIBASE_TOKEN") {
		t.Errorf("status does not say how to see the progress: %s", out.String())
	}
}

func TestVaultCLI_StatusWithATokenShowsTheProgress(t *testing.T) {
	server := (&fakeVaultAPI{sealed: true}).server(t)
	var out bytes.Buffer
	env := map[string]string{"EXCALIBASE_TOKEN": "excali_env"}
	if err := runVaultCLI([]string{"status", "--url", server.URL}, func(k string) string { return env[k] }, &out, secretsFrom(nil)); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out.String(), "unseal progress: 1/3") {
		t.Errorf("status lacks the progress: %s", out.String())
	}
}

func TestVaultCLI_UnsealPromptCountsComeFromTheAdminStatus(t *testing.T) {
	server := (&fakeVaultAPI{sealed: true}).server(t)
	var prompts []string
	read := func(prompt string) (string, error) {
		prompts = append(prompts, prompt)
		if strings.Contains(strings.ToLower(prompt), "token") {
			return "excali_admin", nil
		}
		return "the-key", nil
	}
	if err := runVaultCLI([]string{"unseal", "--url", server.URL}, func(string) string { return "" }, &bytes.Buffer{}, read); err != nil {
		t.Fatalf("unseal: %v", err)
	}
	if len(prompts) != 2 || prompts[1] != "Unseal key (2 of 3): " {
		t.Errorf("prompts = %q, want the key prompt to count from the admin status", prompts)
	}
}

func TestVaultCLI_DefaultURLIsTheLocalServer(t *testing.T) {
	if got := vaultCLIDefaultURL(func(k string) string { return map[string]string{"PORT": "24100"}[k] }); got != "http://127.0.0.1:24100" {
		t.Errorf("default URL = %s", got)
	}
	if got := vaultCLIDefaultURL(func(string) string { return "" }); got != "http://127.0.0.1:24005" {
		t.Errorf("default URL = %s", got)
	}
}

// A password manager pipes the token and the key, one per line.
func TestVaultCLI_PipedSecretsAreReadOneLineAtATime(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })
	_, _ = writer.WriteString("admin-token\nthe-key\n")
	_ = writer.Close()

	read := readSecretFromTerminal(reader)
	for _, want := range []string{"admin-token", "the-key"} {
		got, err := read("prompt: ")
		if err != nil || got != want {
			t.Fatalf("read = %q, %v; want %q", got, err, want)
		}
	}
	if _, err := read("Unseal key (2 of 2): "); err == nil || !strings.Contains(err.Error(), "Unseal key (2 of 2):") {
		t.Fatalf("running out of piped input must name the missing prompt, got %v", err)
	}
}

func TestVaultCLI_UsageErrors(t *testing.T) {
	noSecrets := secretsFrom(nil)
	getenv := func(string) string { return "" }
	for name, args := range map[string][]string{
		"no command":      nil,
		"unknown command": {"rekey"},
		"bad flag":        {"status", "--nope"},
	} {
		err := runVaultCLI(args, getenv, &bytes.Buffer{}, noSecrets)
		if err == nil || !strings.Contains(err.Error(), "Usage: excalibase-provisioning vault") {
			t.Errorf("%s: want the usage text, got %v", name, err)
		}
	}
}

func TestVaultCLI_UnreachableServerIsNamed(t *testing.T) {
	err := runVaultCLI([]string{"status", "--url", "http://127.0.0.1:1"}, func(string) string { return "" }, &bytes.Buffer{}, secretsFrom(nil))
	if err == nil || !strings.Contains(err.Error(), "reach the server at http://127.0.0.1:1") {
		t.Fatalf("want the unreachable address named, got %v", err)
	}
}

// EXC-1218: an uninitialized vault is initialized in Studio, which asks for the admin's sign-in there.
func TestVaultCLI_UnsealOfAnUninitializedVaultSaysWhereToInitialize(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"initialized": false, "sealed": true})
	}))
	defer server.Close()

	err := vaultCLIUnseal(&vaultCLIClient{baseURL: server.URL, http: server.Client()}, func(string) string { return "" }, io.Discard, nil)

	if err == nil || !strings.Contains(err.Error(), "Studio (/setup), signing in there as the platform admin") {
		t.Fatalf("error = %v", err)
	}
}

func TestEffectiveUnsealProvider(t *testing.T) {
	cases := map[string]string{"": "plaintext", "manual": "manual", "awskms": "awskms"}
	for provider, want := range cases {
		if got := effectiveUnsealProvider(config.VaultUnseal{Provider: provider}); got != want {
			t.Errorf("effectiveUnsealProvider(%q) = %q, want %q", provider, got, want)
		}
	}
}
