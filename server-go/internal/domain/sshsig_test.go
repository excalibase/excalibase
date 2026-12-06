package domain

import (
	"crypto/elliptic"
	"crypto/rand"
	"errors"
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
		t.Skip("ssh-keygen not installed")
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
		t.Skipf("ssh-keygen -Y sign unavailable: %v %s", err, out)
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
	pubKey := skECDSAPublicKey(f)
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
