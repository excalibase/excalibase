package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion/cpclient"
	"golang.org/x/crypto/ssh"
)

// forbiddenImports are packages the bastion binary must never link: with no
// way to start a process, no shell or exec can exist.
var forbiddenImports = []string{"os/exec", "plugin"}

func TestBinaryImportsNoExec(t *testing.T) {
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool")
	}
	out, err := exec.Command(goTool, "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := strings.Fields(string(out))
	if len(deps) < 10 {
		t.Fatalf("go list returned too few packages to trust: %v", deps)
	}
	for _, dep := range deps {
		for _, forbidden := range forbiddenImports {
			if dep == forbidden {
				t.Errorf("the bastion binary links %s", dep)
			}
		}
	}
}

var processCalls = []string{"StartProcess", "ForkExec", "syscall.Exec", "unix.Exec"}

func TestBastionSourcesStartNoProcess(t *testing.T) {
	for _, dir := range []string{".", "../../internal/sshbastion", "../../internal/sshbastion/cpclient"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if !strings.HasSuffix(file, "_test.go") {
				assertStartsNoProcess(t, file)
			}
		}
	}
}

func assertStartsNoProcess(t *testing.T, file string) {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range processCalls {
		if strings.Contains(string(src), call) {
			t.Errorf("%s mentions %s", file, call)
		}
	}
}

const (
	testServiceCIDRs = "10.43.0.0/16, fd00:10:96::/108"
	testToken        = "bastion-test"
	testKeyID        = "sshk_11111111111111111111111111111111"
	testSessionID    = "sshs_0123456789abcdef0123456789abcdef"
)

// fakeControlPlane serves the bastion's routes: the host key, a key list
// holding known, and an authorize that allows every open for an address
// the dialer refuses (it is not in the Service range).
type fakeControlPlane struct {
	srv       *httptest.Server
	hostKey   ssh.Signer
	mu        sync.Mutex
	paths     []string
	reports   []string
	hostKeyAt int
}

func newFakeControlPlane(t *testing.T, known ssh.PublicKey) *fakeControlPlane {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(map[string]string{"private_key": string(pem.EncodeToMemory(block)),
		"public_key":  strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))),
		"fingerprint": ssh.FingerprintSHA256(signer.PublicKey())})
	if err != nil {
		t.Fatal(err)
	}
	keys := `{"cursor":"10","snapshot":true,"keys":[]}`
	if known != nil {
		keys = `{"cursor":"10","snapshot":true,"keys":[{"id":"` + testKeyID + `","fingerprint":"` + ssh.FingerprintSHA256(known) + `","revoked":false}]}`
	}
	cp := &fakeControlPlane{hostKey: signer, hostKeyAt: http.StatusOK}
	answers := map[string]string{
		"/api/vault/secrets/ssh-bastion/host-key": string(record),
		"/internal/ssh/keys":                      keys,
		"/internal/ssh/authorize": `{"allow":true,"sessionId":"` + testSessionID + `","projectId":"proj-abcdefghij","engine":"postgres",` +
			`"internalHost":"proj-abcdefghij-rw.proj-abcdefghij.svc","internalPort":5432,"keyId":"` + testKeyID + `","userId":"user-1"}`,
		"/internal/ssh/recheck":  `{"close":[]}`,
		"/internal/ssh/report":   `{"dropped":0}`,
		"/internal/ssh/denylist": `{"cursor":"7","snapshot":true,"entries":[]}`,
	}
	cp.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		cp.mu.Lock()
		cp.paths = append(cp.paths, r.URL.Path)
		if r.URL.Path == "/internal/ssh/report" {
			cp.reports = append(cp.reports, string(body))
		}
		status := cp.hostKeyAt
		cp.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		answer, ok := answers[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/api/vault/secrets/ssh-bastion/host-key" && status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(cp.srv.Close)
	return cp
}

func (cp *fakeControlPlane) called(path string) bool {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	for _, p := range cp.paths {
		if p == path {
			return true
		}
	}
	return false
}

func (cp *fakeControlPlane) reported() []string {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	return append([]string(nil), cp.reports...)
}

// envOf is a full environment pointing at cp with values laid over it; an
// empty value unsets.
func envOf(cp *fakeControlPlane, values map[string]string) func(string) string {
	base := map[string]string{envServiceCIDRs: testServiceCIDRs, envControlPlaneURL: cp.srv.URL, envToken: testToken}
	return func(key string) string {
		if value, ok := values[key]; ok {
			return value
		}
		return base[key]
	}
}

func loopbackListen(t *testing.T, got *string) func(string, string) (net.Listener, error) {
	return func(network, address string) (net.Listener, error) {
		*got = address
		return net.Listen(network, "127.0.0.1:0")
	}
}

func TestRunRefusesToStartWithoutAToken(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	var asked string
	cases := map[string]map[string]string{
		"unset":        {envToken: ""},
		"missing file": {envToken: "", envTokenFile: filepath.Join(t.TempDir(), "absent")},
		"empty file":   {envToken: "", envTokenFile: writeFile(t, "  \n")},
		"blank":        {envToken: "   "},
	}
	for name, env := range cases {
		err := run(context.Background(), envOf(cp, env), loopbackListen(t, &asked))
		if err == nil {
			t.Errorf("%s: run started", name)
		}
	}
	// With no token at all, the error names the settings to fix.
	if err := run(context.Background(), envOf(cp, map[string]string{envToken: ""}), loopbackListen(t, &asked)); err == nil || !strings.Contains(err.Error(), envTokenFile) {
		t.Errorf("unset token: %v", err)
	}
	if cp.called("/api/vault/secrets/ssh-bastion/host-key") {
		t.Error("the host key was asked for without a token")
	}
}

func TestRunRefusesToStartWithoutAControlPlane(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	var asked string
	for name, url := range map[string]string{"unset": "", "not http": "ftp://cp", "no host": "http://"} {
		if err := run(context.Background(), envOf(cp, map[string]string{envControlPlaneURL: url}), loopbackListen(t, &asked)); err == nil {
			t.Errorf("%s: run started", name)
		}
	}
}

func TestRunRefusesToStartWithoutTheHostKey(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable, http.StatusForbidden} {
		cp := newFakeControlPlane(t, nil)
		cp.hostKeyAt = status
		var asked string
		if err := run(context.Background(), envOf(cp, nil), loopbackListen(t, &asked)); err == nil {
			t.Errorf("%d: run started", status)
		}
		if asked != "" {
			t.Errorf("%d: listened before the host key was read", status)
		}
	}
	cp := newFakeControlPlane(t, nil)
	var asked string
	if err := run(context.Background(), envOf(cp, map[string]string{envToken: "another-token"}), loopbackListen(t, &asked)); err == nil {
		t.Error("run started with a token the control plane refuses")
	}
}

func TestRunRefusesBadTimings(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	var asked string
	for _, name := range []string{envKeyPullSeconds, envKeyMaxStaleSeconds, envRecheckSeconds, envRecheckMaxMissed} {
		for _, value := range []string{"0", "-1", "ten", "1.5"} {
			if err := run(context.Background(), envOf(cp, map[string]string{name: value}), loopbackListen(t, &asked)); err == nil {
				t.Errorf("%s=%s: run started", name, value)
			}
		}
	}
	stale := map[string]string{envKeyPullSeconds: "60", envKeyMaxStaleSeconds: "60"}
	if err := run(context.Background(), envOf(cp, stale), loopbackListen(t, &asked)); err == nil {
		t.Error("run started with a max staleness no longer than the pull interval")
	}
}

func TestRunRefusesWhenItCannotListen(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	refused := func(string, string) (net.Listener, error) { return nil, errors.New("address in use") }
	if err := run(context.Background(), envOf(cp, nil), refused); err == nil {
		t.Fatal("run started without a listener")
	}
}

// The dialer needs the cluster's Service range: without it, or with one that
// is not a private Service range, the bastion does not start.
func TestRunRefusesToStartWithoutAServiceRange(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	var asked string
	cases := map[string]string{
		"unset":    "",
		"garbage":  "not-a-cidr",
		"public":   "203.0.113.0/24",
		"too wide": "10.0.0.0/8",
		"one bad":  "10.43.0.0/16,0.0.0.0/0",
		"empty":    " , ",
	}
	for name, cidrs := range cases {
		err := run(context.Background(), envOf(cp, map[string]string{envServiceCIDRs: cidrs}), loopbackListen(t, &asked))
		if err == nil {
			t.Errorf("%s: run started", name)
		}
	}
}

func TestParseServiceCIDRs(t *testing.T) {
	got, err := parseServiceCIDRs(testServiceCIDRs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].String() != "10.43.0.0/16" || got[1].String() != "fd00:10:96::/108" {
		t.Fatalf("parsed %v", got)
	}
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// startRun runs the binary against cp until the test ends and returns the
// address it listens on.
func startRun(t *testing.T, cp *fakeControlPlane, extra map[string]string) (string, string) {
	t.Helper()
	type listened struct{ asked, addr string }
	opened := make(chan listened, 1)
	listen := func(network, address string) (net.Listener, error) {
		ln, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			opened <- listened{asked: address, addr: ln.Addr().String()}
		}
		return ln, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, envOf(cp, extra), listen) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run after cancel: %v", err)
		}
	})
	select {
	case got := <-opened:
		return got.asked, got.addr
	case err := <-done:
		done <- err
		t.Fatalf("run ended before listening: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("run never listened")
	}
	return "", ""
}

func newClientKey(t *testing.T) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func dialBastion(addr string, hostKey ssh.PublicKey, key ssh.Signer) (*ssh.Client, error) {
	cfg := &ssh.ClientConfig{User: "tunnel", Auth: []ssh.AuthMethod{ssh.PublicKeys(key)},
		HostKeyCallback: ssh.FixedHostKey(hostKey), Timeout: 5 * time.Second}
	return ssh.Dial("tcp", addr, cfg)
}

// The binary serves the vault's host key, logs in a key on the pulled list,
// refuses one that is not, asks the control plane about each open and
// reports the open it could not dial.
func TestRunServesWithTheControlPlane(t *testing.T) {
	known := newClientKey(t)
	cp := newFakeControlPlane(t, known.PublicKey())
	asked, addr := startRun(t, cp, nil)
	if asked != defaultListenAddr {
		t.Fatalf("listened on %q, want the default %q", asked, defaultListenAddr)
	}
	if client, err := dialBastion(addr, cp.hostKey.PublicKey(), newClientKey(t)); err == nil {
		_ = client.Close()
		t.Fatal("a key the control plane does not list logged in")
	}
	var client *ssh.Client
	deadline := time.Now().Add(5 * time.Second)
	for {
		var err error
		client, err = dialBastion(addr, cp.hostKey.PublicKey(), known)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a listed key could not log in: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer client.Close()
	payload := ssh.Marshal(struct {
		Host     string
		Port     uint32
		OrigAddr string
		OrigPort uint32
	}{"proj-abcdefghij.db.example.test", 5432, "127.0.0.1", 50000})
	if _, _, err := client.OpenChannel("direct-tcpip", payload); err == nil {
		t.Fatal("a forward opened to an address outside the Service range")
	}
	if !cp.called("/internal/ssh/authorize") {
		t.Fatal("the open was never authorized")
	}
	if !cp.called("/internal/ssh/denylist") {
		t.Fatal("the deny-list was never pulled")
	}
	cp.waitReported(t, testSessionID, "the released session")
	cp.waitReported(t, `"outcome":"auth_failed"`, "the failed login")
}

// waitReported waits for a report carrying want.
func (cp *fakeControlPlane) waitReported(t *testing.T, want, what string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(strings.Join(cp.reported(), ""), want) {
		if time.Now().After(deadline) {
			t.Fatalf("%s was never reported", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRunRefusesABadNodeRange(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	var asked string
	err := run(context.Background(), envOf(cp, map[string]string{envNodeCIDRs: "not-a-cidr"}), loopbackListen(t, &asked))
	if err == nil {
		t.Fatal("run started with a node range it cannot read")
	}
}

// With a health address set, the readiness of the server is served there.
func TestRunServesHealthWhenAsked(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	addrs := make(chan net.Addr, 2)
	asked := make(chan string, 2)
	listen := func(network, address string) (net.Listener, error) {
		ln, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			asked <- address
			addrs <- ln.Addr()
		}
		return ln, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, envOf(cp, map[string]string{envHealthAddr: "127.0.0.1:9466"}), listen) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run after cancel: %v", err)
		}
	}()
	var health net.Addr
	for range 2 {
		select {
		case address := <-asked:
			addr := <-addrs
			if address == "127.0.0.1:9466" {
				health = addr
			}
		case <-time.After(5 * time.Second):
			t.Fatal("run did not open both listeners")
		}
	}
	if health == nil {
		t.Fatal("the health address was never listened on")
	}
	resp, err := http.Get("http://" + health.String() + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz = %d", resp.StatusCode)
	}
}

func TestRunUsesTheConfiguredAddress(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	asked, _ := startRun(t, cp, map[string]string{envListenAddr: "0.0.0.0:2201"})
	if asked != "0.0.0.0:2201" {
		t.Fatalf("listened on %q", asked)
	}
}

func TestRunReadsTheTokenFromAFile(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	startRun(t, cp, map[string]string{envToken: "", envTokenFile: writeFile(t, testToken+"\n")})
	if !cp.called("/api/vault/secrets/ssh-bastion/host-key") {
		t.Fatal("the host key was not fetched")
	}
}

func TestSettingsReachTheServer(t *testing.T) {
	cp := newFakeControlPlane(t, nil)
	cfg, err := loadSettings(envOf(cp, map[string]string{envRecheckSeconds: "7", envRecheckMaxMissed: "5",
		envKeyPullSeconds: "4", envKeyMaxStaleSeconds: "40", envNodeCIDRs: "192.0.2.0/24"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.keyPull != 4*time.Second || cfg.keyMaxStale != 40*time.Second {
		t.Fatalf("key timings %v %v", cfg.keyPull, cfg.keyMaxStale)
	}
	control, err := cpclient.New(cpclient.Config{BaseURL: cp.srv.URL, Token: cfg.token})
	if err != nil {
		t.Fatal(err)
	}
	got := bastionConfig(cfg, cp.hostKey, nil, control, nil, nil)
	if got.RecheckInterval != 7*time.Second || got.RecheckMaxMissed != 5 {
		t.Fatalf("recheck every %v after %d misses", got.RecheckInterval, got.RecheckMaxMissed)
	}
	if got.Authorizer != control || got.Rechecker != control || got.Reports != control || got.HostKey != cp.hostKey ||
		got.DenyList != control || got.Events != control {
		t.Fatal("the server is not wired to the control plane")
	}
	if len(got.NodeCIDRs) != 1 || got.NodeCIDRs[0].String() != "192.0.2.0/24" {
		t.Fatalf("node ranges %v", got.NodeCIDRs)
	}
	defaults, err := loadSettings(envOf(cp, nil))
	if err != nil {
		t.Fatal(err)
	}
	if defaults.keyPull != defaultKeyPull || defaults.keyMaxStale != defaultKeyMaxStale || defaults.recheck != defaultRecheck || defaults.recheckMissed != defaultRecheckMissed {
		t.Fatalf("defaults %+v", defaults)
	}
}
