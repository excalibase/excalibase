// Package sshhostkey keeps the SSH bastion's one host key in the vault
// (EXC-966). Every control-plane replica may try to create it at boot; the
// vault's create-if-absent write lets exactly one win, and every replica then
// serves the stored key. A stored key is never replaced here: a new host key
// shows every customer a changed-key warning, so rotation is a separate,
// announced step.
package sshhostkey

import (
	"context"
	"crypto/ed25519"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/pkg/vault"
	"golang.org/x/crypto/ssh"
)

// The fields of the stored record. Only the private key is secret.
const (
	FieldPrivateKey  = "private_key"
	FieldPublicKey   = "public_key"
	FieldFingerprint = "fingerprint"
)

const defaultSSHPort = 22

var (
	errUnusableKey = errors.New("ssh bastion host key: the stored key is not a usable Ed25519 key; it is kept as it is")
	errLostRead    = errors.New("ssh bastion host key: another replica stored the key but it cannot be read back")
)

// Secrets is the part of the vault the host key needs.
type Secrets interface {
	Get(path string) (map[string]string, error)
	PutIfAbsent(path string, data map[string]string) (bool, error)
}

// HostKey is the public half of the stored host key. It holds no private
// material, so it is safe to print and log.
type HostKey struct {
	public  ssh.PublicKey
	created bool
}

// PublicKey is the host key customers pin.
func (h HostKey) PublicKey() ssh.PublicKey { return h.public }

// Fingerprint is the key's SHA256 fingerprint, as ssh shows it.
func (h HostKey) Fingerprint() string {
	if h.public == nil {
		return ""
	}
	return ssh.FingerprintSHA256(h.public)
}

// Created reports whether this call stored the key.
func (h HostKey) Created() bool { return h.created }

// String names the key by its fingerprint only.
func (h HostKey) String() string { return h.Fingerprint() }

// GoString keeps %#v to the fingerprint as well.
func (h HostKey) GoString() string { return "sshhostkey.HostKey{" + h.Fingerprint() + "}" }

// KnownHostsLine is the line a customer adds to known_hosts to pin the key.
func (h HostKey) KnownHostsLine(host string, port int) string {
	address := host
	if port != defaultSSHPort {
		address = "[" + host + "]:" + strconv.Itoa(port)
	}
	return address + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(h.public)))
}

type generated struct {
	private ed25519.PrivateKey
	public  ssh.PublicKey
}

func (g generated) PublicKey() ssh.PublicKey { return g.public }

// generate makes a fresh Ed25519 key and the vault record that stores it.
func generate(random io.Reader) (generated, map[string]string, error) {
	public, private, err := ed25519.GenerateKey(random)
	if err != nil {
		return generated{}, nil, fmt.Errorf("ssh bastion host key: generate: %w", err)
	}
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		return generated{}, nil, fmt.Errorf("ssh bastion host key: public half: %w", err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		return generated{}, nil, errors.New("ssh bastion host key: cannot encode the new key")
	}
	record := map[string]string{
		FieldPrivateKey:  string(pem.EncodeToMemory(block)),
		FieldPublicKey:   strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic))),
		FieldFingerprint: ssh.FingerprintSHA256(sshPublic),
	}
	return generated{private: private, public: sshPublic}, record, nil
}

// Ensure returns the stored host key, storing a new one first when there is
// none. Two replicas that both find the path empty both generate a key, but
// only one write lands; the other reads the winner's key back and serves it.
func Ensure(secrets Secrets, random io.Reader) (HostKey, error) {
	stored, err := secrets.Get(domain.SSHBastionHostKeyPath)
	if err == nil {
		return parseStored(stored)
	}
	if !errors.Is(err, vault.ErrNotFound) {
		return HostKey{}, fmt.Errorf("ssh bastion host key: read: %w", err)
	}
	fresh, record, err := generate(random)
	if err != nil {
		return HostKey{}, err
	}
	created, err := secrets.PutIfAbsent(domain.SSHBastionHostKeyPath, record)
	if err != nil {
		return HostKey{}, fmt.Errorf("ssh bastion host key: store: %w", err)
	}
	if created {
		return HostKey{public: fresh.public, created: true}, nil
	}
	stored, err = secrets.Get(domain.SSHBastionHostKeyPath)
	if err != nil {
		return HostKey{}, errLostRead
	}
	return parseStored(stored)
}

// parseStored accepts only an Ed25519 key whose recorded public half is its own.
func parseStored(record map[string]string) (HostKey, error) {
	signer, err := ssh.ParsePrivateKey([]byte(record[FieldPrivateKey]))
	if err != nil || signer.PublicKey().Type() != ssh.KeyAlgoED25519 {
		return HostKey{}, errUnusableKey
	}
	recorded, _, _, _, err := ssh.ParseAuthorizedKey([]byte(record[FieldPublicKey]))
	if err != nil || !keysEqual(recorded, signer.PublicKey()) {
		return HostKey{}, errUnusableKey
	}
	return HostKey{public: signer.PublicKey()}, nil
}

func keysEqual(a, b ssh.PublicKey) bool {
	return string(a.Marshal()) == string(b.Marshal())
}

// Keep runs Ensure until it succeeds or ctx ends, waiting interval between
// tries, so a control plane that boots before the vault is unsealed still
// stores the key once it is. It returns the zero key when ctx ends first.
func Keep(ctx context.Context, secrets Secrets, random io.Reader, interval time.Duration, logger *slog.Logger) HostKey {
	for {
		key, err := Ensure(secrets, random)
		if err == nil {
			logCreated(logger, key)
			return key
		}
		logger.Warn("ssh bastion host key not ready, retrying", "error", err.Error(), "retry_in", interval.String())
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return HostKey{}
		case <-timer.C:
		}
	}
}

// logCreated names the key by fingerprint, which customers compare against.
func logCreated(logger *slog.Logger, key HostKey) {
	logger.Info("ssh bastion host key ready", "fingerprint", key.Fingerprint(), "created", key.Created())
}
