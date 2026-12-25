package domain

import (
	"bytes"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

var challengeMessage = []byte("excalibase challenge 0123456789abcdef")

func TestVerifySSHKeyOwnershipAcceptsEveryAlgorithm(t *testing.T) {
	edSigner, _ := newEd25519Key(t)
	p256, _ := newECDSAKey(t, elliptic.P256())
	p384, _ := newECDSAKey(t, elliptic.P384())
	p521, _ := newECDSAKey(t, elliptic.P521())
	rsaSigner, _ := newRSAKey(t, 3072)
	cases := []struct {
		name      string
		signer    ssh.Signer
		algorithm string
	}{
		{"ed25519", edSigner, ""},
		{"ecdsa p256", p256, ""},
		{"ecdsa p384", p384, ""},
		{"ecdsa p521", p521, ""},
		{"rsa sha2-256", rsaSigner, ssh.KeyAlgoRSASHA256},
		{"rsa sha2-512", rsaSigner, ssh.KeyAlgoRSASHA512},
	}
	for _, tc := range cases {
		for _, hash := range []string{hashSHA256, hashSHA512} {
			t.Run(tc.name+" "+hash, func(t *testing.T) {
				opts := defaultSigOptions(tc.signer.PublicKey(), challengeMessage)
				opts.hash = hash
				armored := sshsigWith(t, tc.signer, tc.algorithm, opts)
				if err := VerifySSHKeyOwnership(armored, challengeMessage, tc.signer.PublicKey()); err != nil {
					t.Fatalf("want accepted, got %v", err)
				}
			})
		}
	}
}

func TestVerifySSHKeyOwnershipSecurityKey(t *testing.T) {
	pub, priv := skEd25519PublicKey(t)
	t.Run("user present", func(t *testing.T) {
		armored := signSKEd25519SSHSIG(t, pub, priv, 0x01, challengeMessage)
		if err := VerifySSHKeyOwnership(armored, challengeMessage, pub); err != nil {
			t.Fatalf("want accepted, got %v", err)
		}
	})
	t.Run("no user presence flag", func(t *testing.T) {
		armored := signSKEd25519SSHSIG(t, pub, priv, 0x00, challengeMessage)
		if err := VerifySSHKeyOwnership(armored, challengeMessage, pub); !errors.Is(err, ErrInvalidSSHSignature) {
			t.Fatalf("want ErrInvalidSSHSignature, got %v", err)
		}
	})
	t.Run("tampered message", func(t *testing.T) {
		armored := signSKEd25519SSHSIG(t, pub, priv, 0x01, challengeMessage)
		if err := VerifySSHKeyOwnership(armored, []byte("other"), pub); !errors.Is(err, ErrInvalidSSHSignature) {
			t.Fatalf("want ErrInvalidSSHSignature, got %v", err)
		}
	})
}

func TestVerifySSHKeyOwnershipRefusals(t *testing.T) {
	signer, pub := newEd25519Key(t)
	otherSigner, otherPub := newEd25519Key(t)
	valid := signSSHSIG(t, signer, "", challengeMessage)
	mutate := func(change func(*sigOptions)) string {
		opts := defaultSigOptions(pub, challengeMessage)
		change(&opts)
		return sshsigWith(t, signer, "", opts)
	}
	rsaSigner, rsaPub := newRSAKey(t, 3072)
	sha1RSA := sshsigWith(t, rsaSigner, ssh.KeyAlgoRSA, defaultSigOptions(rsaPub, challengeMessage))
	validBlob := sshsigBlob(t, signer, "", defaultSigOptions(pub, challengeMessage))
	cases := map[string]struct {
		armored string
		message []byte
		key     ssh.PublicKey
	}{
		"wrong namespace":          {mutate(func(o *sigOptions) { o.namespace = "file" }), challengeMessage, pub},
		"empty namespace":          {mutate(func(o *sigOptions) { o.namespace = "" }), challengeMessage, pub},
		"git namespace":            {mutate(func(o *sigOptions) { o.namespace = "git" }), challengeMessage, pub},
		"version 2":                {mutate(func(o *sigOptions) { o.version = 2 }), challengeMessage, pub},
		"version 0":                {mutate(func(o *sigOptions) { o.version = 0 }), challengeMessage, pub},
		"bad magic":                {mutate(func(o *sigOptions) { o.magic = "SSHSIX" }), challengeMessage, pub},
		"reserved not empty":       {mutate(func(o *sigOptions) { o.reserved = "x" }), challengeMessage, pub},
		"hash sha1":                {mutate(func(o *sigOptions) { o.hash = "sha1" }), challengeMessage, pub},
		"hash md5":                 {mutate(func(o *sigOptions) { o.hash = "md5" }), challengeMessage, pub},
		"hash empty":               {mutate(func(o *sigOptions) { o.hash = "" }), challengeMessage, pub},
		"hash uppercase":           {mutate(func(o *sigOptions) { o.hash = "SHA512" }), challengeMessage, pub},
		"embedded key is another":  {signSSHSIG(t, otherSigner, "", challengeMessage), challengeMessage, pub},
		"submitted key is another": {valid, challengeMessage, otherPub},
		"signed by another key":    {mutate(func(o *sigOptions) { o.embedded = pub.Marshal(); o.signature = wireSigBy(t, otherSigner, *o) }), challengeMessage, pub},
		"embedded key garbage":     {mutate(func(o *sigOptions) { o.embedded = []byte("garbage") }), challengeMessage, pub},
		"message differs":          {valid, []byte("different"), pub},
		"empty message":            {valid, nil, pub},
		"sha1 rsa signature":       {sha1RSA, challengeMessage, rsaPub},
		"signature garbage":        {mutate(func(o *sigOptions) { o.signature = []byte("garbage") }), challengeMessage, pub},
		"signature empty":          {mutate(func(o *sigOptions) { o.signature = []byte{} }), challengeMessage, pub},
		"trailing bytes after sig": {armor(append(validBlob, 0x00)), challengeMessage, pub},
		"empty input":              {"", challengeMessage, pub},
		"no armor":                 {strings.ReplaceAll(strings.ReplaceAll(valid, "-----BEGIN SSH SIGNATURE-----", ""), "-----END SSH SIGNATURE-----", ""), challengeMessage, pub},
		"wrong header":             {strings.Replace(valid, "BEGIN SSH SIGNATURE", "BEGIN PGP SIGNATURE", 1), challengeMessage, pub},
		"missing footer":           {strings.Replace(valid, "-----END SSH SIGNATURE-----", "", 1), challengeMessage, pub},
		"text before armor":        {"hello\n" + valid, challengeMessage, pub},
		"text after armor":         {valid + "hello\n", challengeMessage, pub},
		"two armors":               {valid + valid, challengeMessage, pub},
		"bad base64":               {"-----BEGIN SSH SIGNATURE-----\n!!!!\n-----END SSH SIGNATURE-----\n", challengeMessage, pub},
		"oversize":                 {"-----BEGIN SSH SIGNATURE-----\n" + strings.Repeat("A", MaxSSHSignatureBytes) + "\n-----END SSH SIGNATURE-----\n", challengeMessage, pub},
		"nil key":                  {valid, challengeMessage, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := VerifySSHKeyOwnership(tc.armored, tc.message, tc.key)
			if !errors.Is(err, ErrInvalidSSHSignature) {
				t.Fatalf("want ErrInvalidSSHSignature, got %v", err)
			}
		})
	}
}

func wireSigBy(t *testing.T, signer ssh.Signer, opts sigOptions) []byte {
	t.Helper()
	sig, err := signer.Sign(rand.Reader, sshsigSignedData(t, opts))
	if err != nil {
		t.Fatal(err)
	}
	return wireSignature(sig)
}

func TestVerifySSHKeyOwnershipTamperedSignatureBytes(t *testing.T) {
	signer, pub := newEd25519Key(t)
	armored := signSSHSIG(t, signer, "", challengeMessage)
	lines := strings.Split(armored, "\n")
	body := []byte(lines[1])
	if body[10] == 'A' {
		body[10] = 'B'
	} else {
		body[10] = 'A'
	}
	lines[1] = string(body)
	if err := VerifySSHKeyOwnership(strings.Join(lines, "\n"), challengeMessage, pub); !errors.Is(err, ErrInvalidSSHSignature) {
		t.Fatalf("want ErrInvalidSSHSignature, got %v", err)
	}
}

func TestVerifySSHKeyOwnershipAcceptsKeygenOutput(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		missingTool(t, "ssh-keygen not installed")
	}
	dir := t.TempDir()
	for _, keyType := range []string{"ed25519", "ecdsa", "rsa"} {
		t.Run(keyType, func(t *testing.T) {
			signature, pubLine := keygenSign(t, keygen, dir, keyType)
			parsed, err := ParseSSHPublicKey(pubLine)
			if err != nil {
				t.Fatal(err)
			}
			if err := VerifySSHKeyOwnership(signature, challengeMessage, parsed.Key); err != nil {
				t.Fatalf("real ssh-keygen signature refused: %v", err)
			}
			if err := VerifySSHKeyOwnership(signature, []byte("other"), parsed.Key); err == nil {
				t.Fatal("tampered message accepted")
			}
		})
	}
}

func keygenSign(t *testing.T, keygen, dir, keyType string) (string, string) {
	t.Helper()
	keyPath := filepath.Join(dir, "id-"+keyType)
	messagePath := filepath.Join(dir, "challenge-"+keyType)
	if err := os.WriteFile(messagePath, challengeMessage, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-q", "-t", keyType, "-N", "", "-f", keyPath}
	if keyType == "rsa" {
		args = append(args, "-b", "3072")
	}
	if out, err := exec.Command(keygen, args...).CombinedOutput(); err != nil {
		t.Fatalf("keygen: %v %s", err, out)
	}
	if out, err := exec.Command(keygen, "-Y", "sign", "-f", keyPath, "-n", SSHKeyAddNamespace, messagePath).CombinedOutput(); err != nil {
		missingTool(t, fmt.Sprintf("ssh-keygen -Y sign unavailable: %v %s", err, out))
	}
	signature, err := os.ReadFile(messagePath + ".sig")
	if err != nil {
		t.Fatal(err)
	}
	pubLine, err := os.ReadFile(keyPath + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	return string(signature), string(pubLine)
}

func FuzzVerifySSHKeyOwnership(f *testing.F) {
	f.Add("", []byte("m"))
	f.Add("-----BEGIN SSH SIGNATURE-----\nU1NIU0lH\n-----END SSH SIGNATURE-----\n", []byte("m"))
	f.Add("-----BEGIN SSH SIGNATURE-----\n"+strings.Repeat("A", 200)+"\n-----END SSH SIGNATURE-----\n", []byte(""))
	pubKey, _ := skECDSAPublicKey(f)
	f.Fuzz(func(t *testing.T, armored string, message []byte) {
		err := VerifySSHKeyOwnership(armored, message, pubKey)
		if err == nil {
			t.Fatal("random input verified")
		}
		if !errors.Is(err, ErrInvalidSSHSignature) {
			t.Fatalf("error %v does not wrap ErrInvalidSSHSignature", err)
		}
	})
}

func TestVerifySSHKeyOwnershipRefusesShortChallenge(t *testing.T) {
	signer, pub := newEd25519Key(t)
	for _, length := range []int{0, 1, MinSSHChallengeBytes - 1} {
		challenge := bytes.Repeat([]byte("c"), length)
		armored := signSSHSIG(t, signer, "", challenge)
		if err := VerifySSHKeyOwnership(armored, challenge, pub); !errors.Is(err, ErrInvalidSSHSignature) {
			t.Errorf("length %d: want ErrInvalidSSHSignature, got %v", length, err)
		}
	}
	challenge := bytes.Repeat([]byte("c"), MinSSHChallengeBytes)
	if err := VerifySSHKeyOwnership(signSSHSIG(t, signer, "", challenge), challenge, pub); err != nil {
		t.Errorf("minimum length refused: %v", err)
	}
}

func TestVerifySSHKeyOwnershipRefusesKeysTheParserRefuses(t *testing.T) {
	weakSigner, weakPub := newRSAKey(t, 1024)
	armored := signSSHSIG(t, weakSigner, ssh.KeyAlgoRSASHA512, challengeMessage)
	if err := VerifySSHKeyOwnership(armored, challengeMessage, weakPub); !errors.Is(err, ErrInvalidSSHSignature) {
		t.Errorf("1024-bit rsa: want ErrInvalidSSHSignature, got %v", err)
	}
	shortSigner, shortPub := newRSAKey(t, 3071)
	armored = signSSHSIG(t, shortSigner, ssh.KeyAlgoRSASHA512, challengeMessage)
	if err := VerifySSHKeyOwnership(armored, challengeMessage, shortPub); !errors.Is(err, ErrInvalidSSHSignature) {
		t.Errorf("3071-bit rsa: want ErrInvalidSSHSignature, got %v", err)
	}
	signer, _ := newEd25519Key(t)
	valid := signSSHSIG(t, signer, "", challengeMessage)
	var nilCertificate *ssh.Certificate
	if err := VerifySSHKeyOwnership(valid, challengeMessage, nilCertificate); !errors.Is(err, ErrInvalidSSHSignature) {
		t.Errorf("typed nil certificate: want ErrInvalidSSHSignature, got %v", err)
	}
}

func TestVerifySSHKeyOwnershipSizeCapCountsPadding(t *testing.T) {
	signer, pub := newEd25519Key(t)
	valid := signSSHSIG(t, signer, "", challengeMessage)
	padded := strings.Replace(valid, "-----END", strings.Repeat("\n", MaxSSHSignatureBytes)+"-----END", 1)
	if len(padded) <= MaxSSHSignatureBytes {
		t.Fatal("padding too short")
	}
	if err := VerifySSHKeyOwnership(padded, challengeMessage, pub); !errors.Is(err, ErrInvalidSSHSignature) {
		t.Fatalf("want ErrInvalidSSHSignature, got %v", err)
	}
	small := strings.Replace(valid, "-----END", "\n\n-----END", 1)
	if err := VerifySSHKeyOwnership(small, challengeMessage, pub); err != nil {
		t.Fatalf("a little padding must pass: %v", err)
	}
}

func TestVerifySSHKeyOwnershipTrimsSurroundingWhitespace(t *testing.T) {
	signer, pub := newEd25519Key(t)
	valid := signSSHSIG(t, signer, "", challengeMessage)
	if err := VerifySSHKeyOwnership(" \n\n"+valid+"\n  \n", challengeMessage, pub); err != nil {
		t.Fatalf("surrounding whitespace refused: %v", err)
	}
}

func TestVerifySSHKeyOwnershipRefusesTrailingSignatureFieldsOnPlainKeys(t *testing.T) {
	signer, pub := newEd25519Key(t)
	opts := defaultSigOptions(pub, challengeMessage)
	sig, err := signer.Sign(rand.Reader, sshsigSignedData(t, opts))
	if err != nil {
		t.Fatal(err)
	}
	sig.Rest = []byte{0x01, 0x00, 0x00, 0x00, 0x01}
	opts.signature = wireSignature(sig)
	if err := VerifySSHKeyOwnership(armor(assembleSSHSIG(opts)), challengeMessage, pub); !errors.Is(err, ErrInvalidSSHSignature) {
		t.Fatalf("want ErrInvalidSSHSignature, got %v", err)
	}
}

func TestVerifySSHKeyOwnershipSKECDSAFlags(t *testing.T) {
	pub, priv := skECDSAPublicKey(t)
	cases := []struct {
		flags byte
		want  bool
	}{{0x01, true}, {0x05, true}, {0x00, false}, {0x04, false}}
	for _, tc := range cases {
		armored := signSKECDSASSHSIG(t, pub, priv, tc.flags, challengeMessage)
		err := VerifySSHKeyOwnership(armored, challengeMessage, pub)
		if tc.want && err != nil {
			t.Errorf("flags %#x: want accepted, got %v", tc.flags, err)
		}
		if !tc.want && !errors.Is(err, ErrInvalidSSHSignature) {
			t.Errorf("flags %#x: want ErrInvalidSSHSignature, got %v", tc.flags, err)
		}
	}
}

func FuzzVerifySSHKeyOwnershipBlob(f *testing.F) {
	edSigner := fixedEd25519Signer(f)
	edPub := edSigner.PublicKey()
	rsaSigner := fixedRSASigner(f)
	rsaPub := rsaSigner.PublicKey()
	skPub, skPriv := fixedSKEd25519Key(f)
	keys := []ssh.PublicKey{edPub, rsaPub, skPub}
	seeds := [][]byte{
		sshsigBlob(f, edSigner, "", defaultSigOptions(edPub, challengeMessage)),
		sshsigBlob(f, rsaSigner, ssh.KeyAlgoRSASHA512, defaultSigOptions(rsaPub, challengeMessage)),
		decodeForFuzz(f, signSKEd25519SSHSIG(f, skPub, skPriv, 0x01, challengeMessage)),
	}
	for index, seed := range seeds {
		if err := VerifySSHKeyOwnership(armor(seed), challengeMessage, keys[index]); err != nil {
			f.Fatalf("seed %d does not verify: %v", index, err)
		}
		f.Add(uint8(index), seed)
	}
	f.Fuzz(func(t *testing.T, kind uint8, blob []byte) {
		index := int(kind) % len(keys)
		err := VerifySSHKeyOwnership(armor(blob), challengeMessage, keys[index])
		if err == nil && !bytes.Equal(blob, seeds[index]) {
			t.Fatal("a mutated blob verified")
		}
		if err != nil && !errors.Is(err, ErrInvalidSSHSignature) {
			t.Fatalf("error %v does not wrap ErrInvalidSSHSignature", err)
		}
	})
}

func decodeForFuzz(t testing.TB, armored string) []byte {
	t.Helper()
	blob, err := decodeSSHSigArmor(armored)
	if err != nil {
		t.Fatal(err)
	}
	return blob
}

// missingTool skips the test on a developer's machine and fails it in CI
// (EXCALIBASE_REQUIRE_TOOLS), so a test cannot drop out of a run unnoticed.
func missingTool(t *testing.T, message string) {
	t.Helper()
	if os.Getenv("EXCALIBASE_REQUIRE_TOOLS") == "1" {
		t.Fatalf("%s (EXCALIBASE_REQUIRE_TOOLS is set)", message)
	}
	t.Skip(message)
}
