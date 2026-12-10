package sshbastion

import (
	"slices"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"golang.org/x/crypto/ssh"
)

// The crypto policy, in one place (EXC-966 section 3.5). Lists are explicit,
// never the library defaults: no CBC, no SHA-1 key exchange or signature, no
// non-ETM MAC, and a version string that names no library.
const (
	serverVersion = "SSH-2.0-excalibase"
	maxAuthTries  = 6

	// x/crypto supports it but exports no name for it.
	keyExchangeCurve25519LibSSH = "curve25519-sha256@libssh.org"
)

var (
	keyExchanges = []string{ssh.KeyExchangeMLKEM768X25519, ssh.KeyExchangeCurve25519, keyExchangeCurve25519LibSSH}
	ciphers      = []string{ssh.CipherChaCha20Poly1305, ssh.CipherAES256GCM, ssh.CipherAES128GCM}
	macs         = []string{ssh.HMACSHA256ETM, ssh.HMACSHA512ETM}

	// Key types and signature algorithms are the ones a key may be registered
	// with (domain), so what can be added is exactly what can log in.
	acceptedKeyTypes = domain.AcceptedSSHKeyTypes()
)

// newServerConfig allows public-key auth only; password, keyboard-interactive,
// GSSAPI and "none" stay off because their callbacks are never set.
func newServerConfig(hostKey ssh.Signer, keyCallback func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error)) *ssh.ServerConfig {
	cfg := &ssh.ServerConfig{
		Config: ssh.Config{
			KeyExchanges: slices.Clone(keyExchanges),
			Ciphers:      slices.Clone(ciphers),
			MACs:         slices.Clone(macs),
		},
		PublicKeyCallback:       keyCallback,
		PublicKeyAuthAlgorithms: domain.SSHPublicKeyAuthAlgorithms(),
		MaxAuthTries:            maxAuthTries,
		ServerVersion:           serverVersion,
	}
	cfg.AddHostKey(hostKey)
	return cfg
}

func isAcceptedKeyType(keyType string) bool {
	return slices.Contains(acceptedKeyTypes, keyType)
}
