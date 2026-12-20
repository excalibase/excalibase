package handler

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"golang.org/x/crypto/ssh"
)

type fakeProjectReader struct {
	inst *domain.DatabaseInstance
	err  error
}

func (f fakeProjectReader) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	return f.inst, f.err
}

type fakeHostKey struct{ public ssh.PublicKey }

func (f fakeHostKey) PublicKey() ssh.PublicKey { return f.public }
func (f fakeHostKey) Fingerprint() string      { return ssh.FingerprintSHA256(f.public) }
func (f fakeHostKey) KnownHostsLine(host string, port int) string {
	return "[" + host + "] line"
}

func testHostKey(t *testing.T) fakeHostKey {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return fakeHostKey{key}
}

func documentDBProject() *domain.DatabaseInstance {
	return &domain.DatabaseInstance{ProjectID: "proj-abcdefghij", Namespace: "org-proj-abcdefghij", DBType: domain.PostgreSQL, DocumentDB: true,
		Infra: domain.InfraNames{ClusterName: "proj-abcdefghij", VaultKey: "v", CDCKey: "c", BackupPrefix: "b", SecretPrefix: "s", HostLabel: "h"}}
}

func getAccess(t *testing.T, source SSHAccessSource) (*sshTunnelAccess, string) {
	t.Helper()
	h := NewSSHTunnelSwitchHandler(&fakeTunnelSwitches{}, nil)
	h.SetAccess(source)
	w := tunnelSwitchCall(h, http.MethodGet, "", domain.OrgRoleDeveloper, true)
	if w.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Access *sshTunnelAccess `json:"access"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Access, w.Body.String()
}

func TestSSHTunnelAccess_NamesTheAddressKeyAndTargets(t *testing.T) {
	key := testHostKey(t)
	access, _ := getAccess(t, SSHAccessSource{Host: "203.0.113.10", Port: 2222,
		HostKey: func() (SSHHostKey, error) { return key, nil }, Projects: fakeProjectReader{inst: documentDBProject()}})
	if access == nil || access.Status != sshAccessReady || access.Host != "203.0.113.10" || access.Port != 2222 || access.User != sshTunnelUser {
		t.Fatalf("access = %+v", access)
	}
	if access.HostKeyFingerprint != key.Fingerprint() || access.KnownHostsLine != "[203.0.113.10] line" {
		t.Fatalf("host key = %q %q", access.HostKeyFingerprint, access.KnownHostsLine)
	}
	want := []sshTarget{{Engine: "postgres", Host: "proj-abcdefghij", Port: 5432}, {Engine: "documentdb", Host: "proj-abcdefghij", Port: 10260}}
	if len(access.Targets) != len(want) || access.Targets[0] != want[0] || access.Targets[1] != want[1] {
		t.Fatalf("targets = %+v, want %+v", access.Targets, want)
	}
}

func TestSSHTunnelAccess_ShowsNoAddressItCannotStandBehind(t *testing.T) {
	key := testHostKey(t)
	ok := func() (SSHHostKey, error) { return key, nil }
	failing := func() (SSHHostKey, error) { return nil, errors.New("vault is sealed: s3cr3t") }
	project := fakeProjectReader{inst: documentDBProject()}
	cases := map[string]struct {
		source SSHAccessSource
		want   string
	}{
		"no address configured":   {SSHAccessSource{HostKey: ok, Projects: project}, sshAccessNotConfigured},
		"a host and no port":      {SSHAccessSource{Host: "ssh.example.com", HostKey: ok, Projects: project}, sshAccessNotConfigured},
		"no host key reader":      {SSHAccessSource{Host: "ssh.example.com", Port: 22, Projects: project}, sshAccessNotConfigured},
		"a host key not readable": {SSHAccessSource{Host: "ssh.example.com", Port: 22, HostKey: failing, Projects: project}, sshAccessUnavailable},
		"a project not readable": {SSHAccessSource{Host: "ssh.example.com", Port: 22, HostKey: ok,
			Projects: fakeProjectReader{err: errors.New("database down")}}, sshAccessUnavailable},
		"a project that is gone": {SSHAccessSource{Host: "ssh.example.com", Port: 22, HostKey: ok, Projects: fakeProjectReader{}}, sshAccessUnavailable},
	}
	for name, tc := range cases {
		access, body := getAccess(t, tc.source)
		if access == nil || access.Status != tc.want || access.Host != "" || access.Port != 0 || len(access.Targets) != 0 {
			t.Errorf("%s: access = %+v, want status %q and nothing else", name, access, tc.want)
		}
		if strings.Contains(body, "s3cr3t") || strings.Contains(body, "database down") {
			t.Errorf("%s: the answer carries the cause: %s", name, body)
		}
	}
}

// Changing the switch answers with the same access block, so Studio's cache stays whole.
func TestSSHTunnelAccess_IsAlsoOnTheAnswerToAChange(t *testing.T) {
	h := NewSSHTunnelSwitchHandler(&fakeTunnelSwitches{}, nil)
	h.SetAccess(SSHAccessSource{})
	w := tunnelSwitchCall(h, http.MethodPut, `{"enabled":true,"tunnelIgnoresAllowList":false}`, domain.OrgRoleAdmin, true)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"access":{"status":"not_configured"}`) {
		t.Fatalf("PUT = %d %s", w.Code, w.Body.String())
	}
}
