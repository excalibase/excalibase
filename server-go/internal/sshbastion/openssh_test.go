package sshbastion

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// lockedBuffer collects ssh's stderr while the process still writes to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// freeLocalPort names a port nothing listens on right now.
func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func writeOpenSSHFiles(t *testing.T, h *harness, priv ed25519.PrivateKey) (keyFile, knownHostsFile string) {
	t.Helper()
	dir := t.TempDir()
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile = filepath.Join(dir, "id_ed25519")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(block), 0o600); err != nil {
		t.Fatal(err)
	}
	knownHostsFile = filepath.Join(dir, "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize(h.addr)}, h.hostKey)
	if err := os.WriteFile(knownHostsFile, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return keyFile, knownHostsFile
}

// A real OpenSSH client runs `ssh -N -L` through the bastion to the fake
// backend, with the host key pinned.
func TestOpenSSHLocalForward(t *testing.T) {
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no OpenSSH client on this machine")
	}
	h := startBastion(t, allowAll())
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	h.keys.register(t, signer.PublicKey(), keyIDA)
	keyFile, knownHostsFile := writeOpenSSHFiles(t, h, priv)
	host, port, err := net.SplitHostPort(h.addr)
	if err != nil {
		t.Fatal(err)
	}
	localPort := freeLocalPort(t)
	forward := "127.0.0.1:" + strconv.Itoa(localPort) + ":" + testProjectHost + ":" + strconv.Itoa(testProjectPort)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stderr lockedBuffer
	cmd := exec.CommandContext(ctx, sshPath, "-F", "/dev/null", "-N", "-L", forward, "-p", port, "-i", keyFile,
		"-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile="+knownHostsFile, "-o", "ExitOnForwardFailure=yes",
		"-o", "ConnectTimeout=5", testUser+"@"+host)
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	conn := dialWhenListening(t, ctx, localPort, &stderr)
	defer conn.Close()
	echoRoundTrip(t, conn, "hello through openssh")
	calls := h.auth.recorded()
	if len(calls) != 1 || calls[0].KeyID != keyIDA || calls[0].Host != testProjectHost || calls[0].Port != testProjectPort {
		t.Fatalf("authorize calls = %+v", calls)
	}
}

func dialWhenListening(t *testing.T, ctx context.Context, port int, stderr *lockedBuffer) net.Conn {
	t.Helper()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	for ctx.Err() == nil {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			return conn
		}
		select {
		case <-ctx.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
	t.Fatalf("ssh -L never listened on %s; ssh said: %s", addr, stderr.String())
	return nil
}
