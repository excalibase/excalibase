package sshbastion

import (
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"golang.org/x/crypto/ssh"
)

func TestCryptoPolicyIsExplicit(t *testing.T) {
	h := startBastion(t, allowAll())
	cfg := h.server.config
	checks := map[string]struct{ got, want []string }{
		"kex":     {cfg.KeyExchanges, []string{ssh.KeyExchangeMLKEM768X25519, ssh.KeyExchangeCurve25519, "curve25519-sha256@libssh.org"}},
		"ciphers": {cfg.Ciphers, []string{ssh.CipherChaCha20Poly1305, ssh.CipherAES256GCM, ssh.CipherAES128GCM}},
		"macs":    {cfg.MACs, []string{ssh.HMACSHA256ETM, ssh.HMACSHA512ETM}},
		"pubkey":  {cfg.PublicKeyAuthAlgorithms, domain.SSHPublicKeyAuthAlgorithms()},
	}
	for name, check := range checks {
		if !slices.Equal(check.got, check.want) {
			t.Errorf("%s = %v, want %v", name, check.got, check.want)
		}
	}
	if slices.Contains(cfg.PublicKeyAuthAlgorithms, ssh.KeyAlgoRSA) || slices.Contains(cfg.PublicKeyAuthAlgorithms, ssh.InsecureKeyAlgoDSA) {
		t.Error("SHA-1 RSA or DSA is in the signature list")
	}
	if cfg.NoClientAuth || cfg.PasswordCallback != nil || cfg.KeyboardInteractiveCallback != nil || cfg.GSSAPIWithMICConfig != nil {
		t.Error("an auth method other than public key is on")
	}
	if cfg.MaxAuthTries != 6 {
		t.Errorf("MaxAuthTries = %d, want 6", cfg.MaxAuthTries)
	}
}

func TestServerVersionNamesNoLibrary(t *testing.T) {
	h := startBastion(t, allowAll())
	client := h.login(t, newEd25519Signer(t), keyIDA)
	if got := string(client.ServerVersion()); got != "SSH-2.0-excalibase" {
		t.Fatalf("server version = %q", got)
	}
}

func TestWeakTransportIsRefused(t *testing.T) {
	cases := map[string]ssh.Config{
		"cbc cipher":  {Ciphers: []string{ssh.InsecureCipherAES128CBC}},
		"ctr cipher":  {Ciphers: []string{ssh.CipherAES128CTR}, MACs: []string{ssh.HMACSHA256}},
		"sha1 kex":    {KeyExchanges: []string{ssh.InsecureKeyExchangeDH14SHA1}},
		"nist kex":    {KeyExchanges: []string{ssh.KeyExchangeECDHP256}},
		"dh group16":  {KeyExchanges: []string{ssh.KeyExchangeDH16SHA512}},
		"non-etm mac": {Ciphers: []string{ssh.CipherAES256CTR}, MACs: []string{ssh.HMACSHA512}},
	}
	h := startBastion(t, allowAll())
	signer := newEd25519Signer(t)
	h.keys.register(t, signer.PublicKey(), keyIDA)
	for name, transport := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := h.clientConfig(ssh.PublicKeys(signer))
			cfg.Config = transport
			_, err := h.dial(t, cfg)
			if err == nil {
				t.Fatalf("a client offering only %s connected", name)
			}
		})
	}
}

func TestNewRefusesAnIncompleteConfig(t *testing.T) {
	full := Config{HostKey: newHostKey(t), Keys: newFakeKeys(), Authorizer: allowAll(), Dialer: &fakeDialer{}, Reports: &fakeSink{}, DenyList: &fakeDeny{}, Events: &fakeEvents{}, Rechecker: &fakeRecheck{}}
	cases := map[string]func(*Config){
		"host key":   func(c *Config) { c.HostKey = nil },
		"keys":       func(c *Config) { c.Keys = nil },
		"authorizer": func(c *Config) { c.Authorizer = nil },
		"dialer":     func(c *Config) { c.Dialer = nil },
		"reports":    func(c *Config) { c.Reports = nil },
		"deny list":  func(c *Config) { c.DenyList = nil },
		"events":     func(c *Config) { c.Events = nil },
		"rechecker":  func(c *Config) { c.Rechecker = nil },
	}
	for name, drop := range cases {
		cfg := full
		drop(&cfg)
		_, err := New(cfg)
		if err == nil {
			t.Errorf("New accepted a config without a %s", name)
		}
	}
	if _, err := New(full); err != nil {
		t.Fatalf("New refused a full config: %v", err)
	}
}
