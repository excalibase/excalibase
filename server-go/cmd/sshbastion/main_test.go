package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/sshbastion"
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
	for _, dir := range []string{".", "../../internal/sshbastion"} {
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

func writeHostKey(t *testing.T) string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "host_key")
	if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const testServiceCIDRs = "10.43.0.0/16, fd00:10:96::/108"

// envOf is a full environment with values laid over it; an empty value unsets.
func envOf(values map[string]string) func(string) string {
	return func(key string) string {
		if value, ok := values[key]; ok {
			return value
		}
		if key == envServiceCIDRs {
			return testServiceCIDRs
		}
		return ""
	}
}

func loopbackListen(t *testing.T, got *string) func(string, string) (net.Listener, error) {
	return func(network, address string) (net.Listener, error) {
		*got = address
		return net.Listen(network, "127.0.0.1:0")
	}
}

func TestRunRefusesToStartWithoutAHostKey(t *testing.T) {
	var asked string
	cases := map[string]map[string]string{
		"unset":       {},
		"missing":     {envHostKeyFile: filepath.Join(t.TempDir(), "absent")},
		"not a key":   {envHostKeyFile: writeFile(t, "not a key")},
		"not ed25519": {envHostKeyFile: writeECDSAHostKey(t)},
		"too large":   {envHostKeyFile: writeFile(t, strings.Repeat("k", maxHostKeyBytes+1))},
	}
	for name, env := range cases {
		err := run(context.Background(), envOf(env), loopbackListen(t, &asked))
		if err == nil {
			t.Errorf("%s: run started", name)
		}
	}
}

func writeECDSAHostKey(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(key, "")
	if err != nil {
		t.Fatal(err)
	}
	return writeFile(t, string(pem.EncodeToMemory(block)))
}

func TestRunRefusesWhenItCannotListen(t *testing.T) {
	refused := func(string, string) (net.Listener, error) { return nil, errors.New("address in use") }
	err := run(context.Background(), envOf(map[string]string{envHostKeyFile: writeHostKey(t)}), refused)
	if err == nil {
		t.Fatal("run started without a listener")
	}
}

func TestUnwiredControlPlaneRefusesEverything(t *testing.T) {
	_, ok := (noKeys{}).KeyIDFor("SHA256:anything")
	if ok {
		t.Error("the empty key list knew a key")
	}
	_, err := (refuseAll{}).Authorize(context.Background(), sshbastion.AuthorizeRequest{})
	if err == nil {
		t.Error("the unwired authorizer did not refuse")
	}
	if (unsentReports{}).SendCloses(context.Background(), []sshbastion.CloseReport{{}}) == nil {
		t.Error("the unwired report sink claimed a send")
	}
	_, pullErr := (unpulledDenyList{}).DenyAfter(context.Background(), "")
	if pullErr == nil {
		t.Error("the unwired deny-list claimed a pull")
	}
	if (unsentReports{}).SendEvents(context.Background(), []sshbastion.EventReport{{}}) == nil {
		t.Error("the unwired event sink claimed a send")
	}
	_, recheckErr := (unansweredRecheck{}).Recheck(context.Background(), []string{"sshs_x"})
	if recheckErr == nil {
		t.Error("the unwired recheck answered, so no missed recheck would ever close a tunnel")
	}
}

// The dialer needs the cluster's Service range: without it, or with one that
// is not a private Service range, the bastion does not start.
func TestRunRefusesToStartWithoutAServiceRange(t *testing.T) {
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
		err := run(context.Background(), envOf(map[string]string{envHostKeyFile: writeHostKey(t), envServiceCIDRs: cidrs}), loopbackListen(t, &asked))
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

// Until the control-plane client exists, the binary serves SSH but no key
// can log in and no channel can open.
func TestRunServesAndRefusesEveryKey(t *testing.T) {
	type listened struct {
		asked string
		addr  net.Addr
	}
	opened := make(chan listened, 1)
	listen := func(network, address string) (net.Listener, error) {
		ln, err := net.Listen(network, "127.0.0.1:0")
		if err == nil {
			opened <- listened{asked: address, addr: ln.Addr()}
		}
		return ln, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- run(ctx, envOf(map[string]string{envHostKeyFile: writeHostKey(t)}), listen) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("run after cancel: %v", err)
		}
	}()

	var got listened
	select {
	case got = <-opened:
	case err := <-done:
		done <- err
		t.Fatalf("run ended before listening: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("run never listened")
	}
	if got.asked != defaultListenAddr {
		t.Fatalf("listened on %q, want the default %q", got.asked, defaultListenAddr)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ClientConfig{User: "tunnel", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second} //NOSONAR test client against a throwaway host key
	if client, err := ssh.Dial("tcp", got.addr.String(), cfg); err == nil {
		_ = client.Close()
		t.Fatal("a key logged in to a bastion with no key list")
	}
}

func TestRunUsesTheConfiguredAddress(t *testing.T) {
	var asked string
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	env := envOf(map[string]string{envHostKeyFile: writeHostKey(t), envListenAddr: "0.0.0.0:2201"})
	if err := run(ctx, env, loopbackListen(t, &asked)); err != nil {
		t.Fatalf("run: %v", err)
	}
	if asked != "0.0.0.0:2201" {
		t.Fatalf("listened on %q", asked)
	}
}

func TestRunRefusesABadNodeRange(t *testing.T) {
	var asked string
	env := envOf(map[string]string{envHostKeyFile: writeHostKey(t), envNodeCIDRs: "not-a-cidr"})
	err := run(context.Background(), env, loopbackListen(t, &asked))
	if err == nil {
		t.Fatal("run started with a node range it cannot read")
	}
}

// With a health address set, the readiness of the server is served there.
func TestRunServesHealthWhenAsked(t *testing.T) {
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
	env := envOf(map[string]string{envHostKeyFile: writeHostKey(t), envHealthAddr: "127.0.0.1:9466"})
	go func() { done <- run(ctx, env, listen) }()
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
