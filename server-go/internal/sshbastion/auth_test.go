package sshbastion

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"io"
	"math/big"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

const (
	keyIDB         = "sshk_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	skApplication  = "ssh:"
	skUserPresence = 0x01
)

var (
	rsaOnce sync.Once
	rsaKey  *rsa.PrivateKey
)

func rsa3072(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	rsaOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 3072)
		if err != nil {
			panic(err)
		}
		rsaKey = key
	})
	return rsaKey
}

func signerFor(t *testing.T, key any) ssh.Signer {
	t.Helper()
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func ecdsaSigner(t *testing.T, curve elliptic.Curve) ssh.Signer {
	t.Helper()
	key, err := ecdsa.GenerateKey(curve, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signerFor(t, key)
}

// rsaSignerLimitedTo signs only with the named algorithms.
func rsaSignerLimitedTo(t *testing.T, algorithms ...string) ssh.Signer {
	t.Helper()
	signer, err := ssh.NewSignerWithAlgorithms(signerFor(t, rsa3072(t)).(ssh.AlgorithmSigner), algorithms)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

// skSigner stands in for a hardware key: it signs the way a FIDO
// authenticator does (application digest, flags, counter, message digest).
type skSigner struct {
	pub  ssh.PublicKey
	sign func(digest []byte) ([]byte, error)
}

func (s *skSigner) PublicKey() ssh.PublicKey { return s.pub }

func (s *skSigner) Sign(_ io.Reader, data []byte) (*ssh.Signature, error) {
	appDigest := sha256.Sum256([]byte(skApplication))
	dataDigest := sha256.Sum256(data)
	const counter = 7
	signed := ssh.Marshal(struct {
		ApplicationDigest []byte `ssh:"rest"`
		Flags             byte
		Counter           uint32
		MessageDigest     []byte `ssh:"rest"`
	}{appDigest[:], skUserPresence, counter, dataDigest[:]})
	blob, err := s.sign(signed)
	if err != nil {
		return nil, err
	}
	return &ssh.Signature{Format: s.pub.Type(), Blob: blob, Rest: ssh.Marshal(struct {
		Flags   byte
		Counter uint32
	}{skUserPresence, counter})}, nil
}

func skEd25519Signer(t *testing.T) ssh.Signer {
	t.Helper()
	pubKey, privKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wire := ssh.Marshal(struct {
		Type        string
		Key         []byte
		Application string
	}{ssh.KeyAlgoSKED25519, pubKey, skApplication})
	pub, err := ssh.ParsePublicKey(wire)
	if err != nil {
		t.Fatal(err)
	}
	return &skSigner{pub: pub, sign: func(signed []byte) ([]byte, error) {
		return ed25519.Sign(privKey, signed), nil
	}}
}

func skECDSASigner(t *testing.T) ssh.Signer {
	t.Helper()
	privKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := privKey.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	wire := ssh.Marshal(struct {
		Type        string
		Curve       string
		Key         []byte
		Application string
	}{ssh.KeyAlgoSKECDSA256, "nistp256", point, skApplication})
	pub, err := ssh.ParsePublicKey(wire)
	if err != nil {
		t.Fatal(err)
	}
	return &skSigner{pub: pub, sign: func(signed []byte) ([]byte, error) {
		digest := sha256.Sum256(signed)
		r, s, err := ecdsa.Sign(rand.Reader, privKey, digest[:])
		if err != nil {
			return nil, err
		}
		return ssh.Marshal(struct{ R, S *big.Int }{r, s}), nil
	}}
}

// dsaLookalike presents a well-formed ssh-dss public key. Its signature is
// never checked: the algorithm must be refused before that.
type dsaLookalike struct{ pub ssh.PublicKey }

func (d dsaLookalike) PublicKey() ssh.PublicKey { return d.pub }

func (d dsaLookalike) Sign(io.Reader, []byte) (*ssh.Signature, error) {
	return &ssh.Signature{Format: ssh.InsecureKeyAlgoDSA, Blob: make([]byte, 40)}, nil
}

// dsaKey is a stand-in ssh-dss public key. x/crypto/ssh no longer parses DSA
// keys at all, so the test builds the key itself with a well-formed wire blob.
type dsaKey struct{ blob []byte }

func (k dsaKey) Type() string    { return ssh.InsecureKeyAlgoDSA }
func (k dsaKey) Marshal() []byte { return k.blob }
func (k dsaKey) Verify([]byte, *ssh.Signature) error {
	return errors.New("dsa is refused")
}

func dsaPublicKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	bits := func(n int) *big.Int {
		v, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), uint(n-1)))
		if err != nil {
			t.Fatal(err)
		}
		return v.SetBit(v, n-1, 1)
	}
	wire := ssh.Marshal(struct {
		Type       string
		P, Q, G, Y *big.Int
	}{ssh.InsecureKeyAlgoDSA, bits(1024), bits(160), big.NewInt(2), bits(1000)})
	return dsaKey{blob: wire}
}

func TestPasswordAndKeyboardInteractiveAreRefused(t *testing.T) {
	h := startBastion(t, allowAll())
	answer := func(string, string, []string, []bool) ([]string, error) { return []string{"hunter2"}, nil }
	for name, method := range map[string]ssh.AuthMethod{
		"password":             ssh.Password("hunter2"),
		"keyboard-interactive": ssh.KeyboardInteractive(answer),
		"none":                 nil,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := h.clientConfig()
			if method != nil {
				cfg.Auth = []ssh.AuthMethod{method}
			}
			_, err := h.dial(t, cfg)
			if err == nil {
				t.Fatalf("%s logged in", name)
			}
		})
	}
}

func TestUnknownKeyIsRefused(t *testing.T) {
	h := startBastion(t, allowAll())
	_, err := h.dial(t, h.clientConfig(ssh.PublicKeys(newEd25519Signer(t))))
	if err == nil {
		t.Fatal("an unregistered key logged in")
	}
}

func TestDSAKeyIsRefusedEvenWhenListed(t *testing.T) {
	h := startBastion(t, allowAll())
	signer := dsaLookalike{pub: dsaPublicKey(t)}
	h.keys.register(t, signer.pub, keyIDA)
	_, err := h.dial(t, h.clientConfig(ssh.PublicKeys(signer)))
	if err == nil {
		t.Fatal("a DSA key logged in")
	}
	if h.keys.lookupCount() != 0 {
		t.Fatal("a DSA key reached the key directory")
	}
}

func TestSHA1RSASignatureIsRefused(t *testing.T) {
	h := startBastion(t, allowAll())
	sha1Only := rsaSignerLimitedTo(t, ssh.KeyAlgoRSA)
	h.keys.register(t, sha1Only.PublicKey(), keyIDA)
	_, err := h.dial(t, h.clientConfig(ssh.PublicKeys(sha1Only)))
	if err == nil {
		t.Fatal("an ssh-rsa (SHA-1) signature logged in")
	}
	if _, err := h.dial(t, h.clientConfig(ssh.PublicKeys(rsaSignerLimitedTo(t, ssh.KeyAlgoRSASHA256)))); err != nil {
		t.Fatalf("the same key with rsa-sha2-256 was refused: %v", err)
	}
}

func TestEveryAcceptedKeyTypeCanOpenAForward(t *testing.T) {
	signers := map[string]func(*testing.T) ssh.Signer{
		"ed25519":           newEd25519Signer,
		"ecdsa-p256":        func(t *testing.T) ssh.Signer { return ecdsaSigner(t, elliptic.P256()) },
		"ecdsa-p384":        func(t *testing.T) ssh.Signer { return ecdsaSigner(t, elliptic.P384()) },
		"ecdsa-p521":        func(t *testing.T) ssh.Signer { return ecdsaSigner(t, elliptic.P521()) },
		"rsa-sha2-256":      func(t *testing.T) ssh.Signer { return rsaSignerLimitedTo(t, ssh.KeyAlgoRSASHA256) },
		"rsa-sha2-512":      func(t *testing.T) ssh.Signer { return rsaSignerLimitedTo(t, ssh.KeyAlgoRSASHA512) },
		"sk-ssh-ed25519":    skEd25519Signer,
		"sk-ecdsa-nistp256": skECDSASigner,
	}
	for name, makeSigner := range signers {
		t.Run(name, func(t *testing.T) {
			h := startBastion(t, allowAll())
			client := h.login(t, makeSigner(t), keyIDA)
			ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
			if err != nil {
				t.Fatalf("open forward: %v", err)
			}
			defer ch.Close()
			go ssh.DiscardRequests(reqs)
			echoRoundTrip(t, ch, name)
			if calls := h.auth.recorded(); len(calls) != 1 || calls[0].KeyID != keyIDA {
				t.Fatalf("authorize calls = %+v", calls)
			}
		})
	}
}

// forgedSigner offers victim's public key but cannot sign for it. Its
// signature carries an algorithm the server refuses before verifying, which
// fails this key without ending the connection, so the client goes on to its
// next key.
type forgedSigner struct{ victim ssh.PublicKey }

func (f forgedSigner) PublicKey() ssh.PublicKey { return f.victim }

func (f forgedSigner) Sign(io.Reader, []byte) (*ssh.Signature, error) {
	return &ssh.Signature{Format: "forged@example.test", Blob: make([]byte, ed25519.SignatureSize)}, nil
}

// The CVE-2024-45337 shape: the client offers registered key A (the server's
// callback runs for it) but never proves it holds A, then logs in with its
// own registered key B. Every open must be authorized as B.
func TestIdentityIsTheKeyThatSignedNotAKeyMerelyOffered(t *testing.T) {
	h := startBastion(t, allowAll())
	victim := newEd25519Signer(t)
	attacker := newEd25519Signer(t)
	h.keys.register(t, victim.PublicKey(), keyIDA)
	h.keys.register(t, attacker.PublicKey(), keyIDB)

	client, err := h.dial(t, h.clientConfig(ssh.PublicKeys(forgedSigner{victim: victim.PublicKey()}, attacker)))
	if err != nil {
		t.Fatalf("login with B after offering A: %v", err)
	}
	if !h.keys.lookedUp(ssh.FingerprintSHA256(victim.PublicKey())) {
		t.Fatal("the server never considered key A; the test does not exercise the callback")
	}
	ch, reqs, err := client.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("open forward: %v", err)
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)

	calls := h.auth.recorded()
	if len(calls) != 1 || calls[0].KeyID != keyIDB {
		t.Fatalf("authorize calls = %+v, want one call as key B", calls)
	}
}

// beforeSign runs hook once, after the server accepted the key's query and
// before the signature that completes the login.
type beforeSign struct {
	ssh.Signer
	once *sync.Once
	hook func()
}

func (b beforeSign) Sign(random io.Reader, data []byte) (*ssh.Signature, error) {
	b.once.Do(b.hook)
	return b.Signer.Sign(random, data)
}

// Within one connection x/crypto re-runs the callback for the signing key, so
// the last key queried there is always the signer. What this server could
// still mix up is a key from another connection: here key A is accepted on a
// second connection in the middle of B's login, so a server-wide "last key"
// would be A both when B's login completes and when B opens a channel.
func TestIdentityIsNotTheServersMostRecentlyAcceptedKey(t *testing.T) {
	h := startBastion(t, allowAll())
	victim := newEd25519Signer(t)
	attacker := newEd25519Signer(t)
	h.keys.register(t, victim.PublicKey(), keyIDA)
	h.keys.register(t, attacker.PublicKey(), keyIDB)

	offerA := func() {
		if _, err := h.dial(t, h.clientConfig(ssh.PublicKeys(forgedSigner{victim: victim.PublicKey()}))); err == nil {
			t.Error("a forged signature for A logged in")
		}
	}
	clientB, err := h.dial(t, h.clientConfig(ssh.PublicKeys(beforeSign{Signer: attacker, once: &sync.Once{}, hook: offerA})))
	if err != nil {
		t.Fatalf("login with B: %v", err)
	}
	if !h.keys.lookedUp(ssh.FingerprintSHA256(victim.PublicKey())) {
		t.Fatal("key A was never accepted during B's login; the test does not exercise the mix-up")
	}
	ch, reqs, err := clientB.OpenChannel("direct-tcpip", directTCPIPPayload(testProjectHost, testProjectPort))
	if err != nil {
		t.Fatalf("open forward: %v", err)
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	if calls := h.auth.recorded(); len(calls) != 1 || calls[0].KeyID != keyIDB {
		t.Fatalf("authorize calls = %+v, want one call as key B", calls)
	}
}

func TestKeyCallbackRefusesTypesOutsideThePolicy(t *testing.T) {
	h := startBastion(t, allowAll())
	pub := dsaPublicKey(t)
	h.keys.register(t, pub, keyIDA)
	_, err := h.server.publicKey(nil, pub)
	if err == nil {
		t.Fatal("the key callback accepted a DSA key")
	}
	if h.keys.lookupCount() != 0 {
		t.Fatal("a DSA key was looked up")
	}
}

func TestConnectionWithoutAnIdentityGetsNoChannel(t *testing.T) {
	_, ok := identityFrom(nil)
	if ok {
		t.Fatal("nil permissions gave an identity")
	}
	_, ok = identityFrom(&ssh.Permissions{Extensions: map[string]string{}})
	if ok {
		t.Fatal("empty permissions gave an identity")
	}
}
