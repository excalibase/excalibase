package domain

import (
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestParseSSHPublicKeyAcceptsEveryAllowedAlgorithm(t *testing.T) {
	_, ed := newEd25519Key(t)
	_, p256 := newECDSAKey(t, elliptic.P256())
	_, p384 := newECDSAKey(t, elliptic.P384())
	_, p521 := newECDSAKey(t, elliptic.P521())
	_, rsa3072 := newRSAKey(t, 3072)
	skEd, _ := skEd25519PublicKey(t)
	skEC, _ := skECDSAPublicKey(t)
	cases := map[string]ssh.PublicKey{
		"ssh-ed25519":         ed,
		"ecdsa-sha2-nistp256": p256,
		"ecdsa-sha2-nistp384": p384,
		"ecdsa-sha2-nistp521": p521,
		"ssh-rsa":             rsa3072,
		typeSKECDSA:           skEC,
		typeSKEd25519:         skEd,
	}
	for algorithm, pub := range cases {
		t.Run(algorithm, func(t *testing.T) {
			assertParsedKey(t, pub, algorithm)
		})
	}
}

func assertParsedKey(t *testing.T, pub ssh.PublicKey, algorithm string) {
	t.Helper()
	parsed, err := ParseSSHPublicKey(authorizedLine(pub, "me@laptop"))
	if err != nil {
		t.Fatalf("want accepted, got %v", err)
	}
	if parsed.Algorithm != algorithm {
		t.Errorf("algorithm = %q, want %q", parsed.Algorithm, algorithm)
	}
	if parsed.Fingerprint != ssh.FingerprintSHA256(pub) || !strings.HasPrefix(parsed.Fingerprint, "SHA256:") {
		t.Errorf("fingerprint = %q, want %q", parsed.Fingerprint, ssh.FingerprintSHA256(pub))
	}
	if parsed.Key.Type() != pub.Type() {
		t.Errorf("parsed key type = %q", parsed.Key.Type())
	}
}

func TestParseSSHPublicKeyStripsComment(t *testing.T) {
	_, pub := newEd25519Key(t)
	withComment, err := ParseSSHPublicKey(authorizedLine(pub, "someone@host extra words"))
	if err != nil {
		t.Fatal(err)
	}
	without, err := ParseSSHPublicKey(authorizedLine(pub, ""))
	if err != nil {
		t.Fatal(err)
	}
	if withComment.PublicKey != without.PublicKey {
		t.Errorf("canonical blob differs with a comment: %q vs %q", withComment.PublicKey, without.PublicKey)
	}
	if strings.Contains(withComment.PublicKey, "someone") {
		t.Error("comment leaked into the canonical blob")
	}
}

func TestParseSSHPublicKeyRefusals(t *testing.T) {
	_, ed := newEd25519Key(t)
	_, ed2 := newEd25519Key(t)
	_, rsa2048 := newRSAKey(t, 2048)
	line := authorizedLine(ed, "")
	cases := map[string]string{
		"empty":                "",
		"blank":                "   \t ",
		"garbage":              "not a key",
		"comment line":         "# " + line,
		"truncated blob":       line[:len(line)-12],
		"unknown type":         "ssh-unknown " + strings.Fields(line)[1],
		"two keys":             line + "\n" + authorizedLine(ed2, ""),
		"trailing newline key": line + "\n" + line,
		"carriage return":      line + "\r" + authorizedLine(ed2, ""),
		"option command":       `command="/bin/true" ` + line,
		"option from":          `from="10.0.0.1" ` + line,
		"option permitopen":    `permitopen="a:1" ` + line,
		"option no-pty":        "no-pty " + line,
		"dsa":                  dsaPublicKeyLine(),
		"rsa 2048":             authorizedLine(rsa2048, ""),
		"too long":             line + " " + strings.Repeat("a", MaxSSHPublicKeyBytes),
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			parsed, err := ParseSSHPublicKey(input)
			if err == nil {
				t.Fatalf("want refusal, got %+v", parsed)
			}
			if !errors.Is(err, ErrInvalidSSHKey) {
				t.Errorf("error %v does not wrap ErrInvalidSSHKey", err)
			}
		})
	}
}

func TestParseSSHPublicKeyRefusesCertificates(t *testing.T) {
	signer, pub := newEd25519Key(t)
	cert := &ssh.Certificate{
		Key:             pub,
		CertType:        ssh.UserCert,
		ValidPrincipals: []string{"someone"},
		ValidBefore:     ssh.CertTimeInfinity,
	}
	if err := cert.SignCert(rand.Reader, signer); err != nil {
		t.Fatal(err)
	}
	line := cert.Type() + " " + base64Std(cert.Marshal())
	_, err := ParseSSHPublicKey(line)
	if !errors.Is(err, ErrInvalidSSHKey) {
		t.Fatalf("want ErrInvalidSSHKey for a certificate, got %v", err)
	}
}

func TestParseSSHPublicKeyKeepsRSAAt3072AndAbove(t *testing.T) {
	_, rsa4096 := newRSAKey(t, 4096)
	if _, err := ParseSSHPublicKey(authorizedLine(rsa4096, "")); err != nil {
		t.Fatalf("4096-bit RSA refused: %v", err)
	}
}

func TestParseSSHPublicKeyErrorsNeverEchoInput(t *testing.T) {
	_, err := ParseSSHPublicKey("secret-token-123 AAAA")
	if err == nil {
		t.Fatal("want error")
	}
	if strings.Contains(err.Error(), "secret-token-123") {
		t.Errorf("error echoes input: %v", err)
	}
}

func TestValidateSSHKeyName(t *testing.T) {
	ok := []string{"laptop", "my key 2", "ключ", strings.Repeat("a", 64)}
	for _, name := range ok {
		if got, err := ValidateSSHKeyName("  " + name + " "); err != nil || got != name {
			t.Errorf("name %q: got %q, %v", name, got, err)
		}
	}
	bad := []string{"", "   ", strings.Repeat("a", 65), "tab\there", "new\nline", "nul\x00", "bad\xffutf8", "esc\x1b[0m"}
	for _, name := range bad {
		if _, err := ValidateSSHKeyName(name); !errors.Is(err, ErrInvalidSSHKey) {
			t.Errorf("name %q: want ErrInvalidSSHKey, got %v", name, err)
		}
	}
}

func TestSSHKeyLimits(t *testing.T) {
	limits := DefaultSSHKeyLimits()
	if limits.MaxActive != 10 || limits.AddsPerHour != 5 || limits.MaxLifetime != 50 {
		t.Fatalf("defaults = %+v", limits)
	}
	cases := []struct {
		name                    string
		active, lastHour, total int
		wantErr                 bool
	}{
		{"fresh", 0, 0, 0, false},
		{"one below every limit", 9, 4, 49, false},
		{"active at limit", 10, 0, 10, true},
		{"adds per hour at limit", 1, 5, 6, true},
		{"lifetime at limit", 2, 0, 50, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := limits.Check(tc.active, tc.lastHour, tc.total)
			if tc.wantErr && !errors.Is(err, ErrSSHKeyLimit) {
				t.Errorf("want ErrSSHKeyLimit, got %v", err)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("want nil, got %v", err)
			}
		})
	}
}

func TestDefaultSSHKeyExpiryIsOneYear(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	if got, want := DefaultSSHKeyExpiry(now), time.Date(2027, 12, 7, 10, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("expiry = %v, want %v", got, want)
	}
}

func TestSSHKeyUsableAt(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)
	cases := []struct {
		name      string
		expiresAt *time.Time
		revokedAt *time.Time
		want      bool
	}{
		{"no expiry", nil, nil, true},
		{"future expiry", &future, nil, true},
		{"expired", &past, nil, false},
		{"expires exactly now", &now, nil, false},
		{"revoked", nil, &past, false},
		{"revoked and valid expiry", &future, &past, false},
	}
	for _, tc := range cases {
		if got := SSHKeyUsableAt(now, tc.expiresAt, tc.revokedAt); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSSHPublicKeyAuthAlgorithms(t *testing.T) {
	got := SSHPublicKeyAuthAlgorithms()
	want := []string{
		"ssh-ed25519", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521",
		typeSKEd25519, typeSKECDSA, "rsa-sha2-256", "rsa-sha2-512",
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("algorithms = %v, want %v", got, want)
	}
	got[0] = "tampered"
	if SSHPublicKeyAuthAlgorithms()[0] != "ssh-ed25519" {
		t.Error("the returned list aliases package state")
	}
}

func TestSSHPublicKeyAuthAlgorithmsExcludeSHA1AndAreSupportedByTheLibrary(t *testing.T) {
	supported := ssh.SupportedAlgorithms().PublicKeyAuths
	for _, name := range SSHPublicKeyAuthAlgorithms() {
		if name == ssh.KeyAlgoRSA || name == ssh.KeyAlgoDSA {
			t.Errorf("%s must never be offered", name)
		}
		found := false
		for _, s := range supported {
			found = found || s == name
		}
		if !found {
			t.Errorf("%s is not in the library's supported list", name)
		}
	}
}

func TestEveryAcceptedKeyTypeCanAuthenticate(t *testing.T) {
	offered := map[string]bool{}
	for _, name := range SSHPublicKeyAuthAlgorithms() {
		offered[name] = true
	}
	for _, keyType := range AcceptedSSHKeyTypes() {
		signAlgorithms := SSHSignAlgorithmsFor(keyType)
		if len(signAlgorithms) == 0 {
			t.Errorf("%s has no sign algorithm", keyType)
		}
		for _, name := range signAlgorithms {
			if !offered[name] {
				t.Errorf("%s signs with %s, which the server does not offer", keyType, name)
			}
		}
	}
	if got := SSHSignAlgorithmsFor("ssh-rsa"); len(got) != 2 || got[0] != "rsa-sha2-256" || got[1] != "rsa-sha2-512" {
		t.Errorf("rsa sign algorithms = %v", got)
	}
	if got := SSHSignAlgorithmsFor("ssh-dss"); len(got) != 0 {
		t.Errorf("dsa sign algorithms = %v", got)
	}
}

func FuzzParseSSHPublicKey(f *testing.F) {
	seeds := []string{
		"", "ssh-ed25519", "ssh-ed25519 AAAA", "ssh-rsa AAAAB3NzaC1yc2E", "command=\"x\" ssh-ed25519 AAAA",
		dsaPublicKeyLine(), "\x00\xff", strings.Repeat("A", 9000), "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIA== c\nssh-ed25519 AAAA",
	}
	for _, seed := range seeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		parsed, err := ParseSSHPublicKey(input)
		if err != nil {
			if !errors.Is(err, ErrInvalidSSHKey) {
				t.Fatalf("error %v does not wrap ErrInvalidSSHKey", err)
			}
			return
		}
		if len(input) > MaxSSHPublicKeyBytes {
			t.Fatal("accepted an over-long input")
		}
		if parsed.Fingerprint == "" || parsed.PublicKey == "" || parsed.Key == nil {
			t.Fatalf("incomplete result %+v", parsed)
		}
	})
}

func TestParseSSHPublicKeyRefusesWeakRSAExponent(t *testing.T) {
	modulus := new(big.Int).Lsh(big.NewInt(1), 3071)
	modulus.Add(modulus, big.NewInt(1))
	for _, exponent := range []int64{3, 65536} {
		blob := ssh.Marshal(struct {
			Name string
			E    *big.Int
			N    *big.Int
		}{ssh.KeyAlgoRSA, big.NewInt(exponent), modulus})
		line := "ssh-rsa " + base64Std(blob)
		if _, err := ParseSSHPublicKey(line); !errors.Is(err, ErrInvalidSSHKey) {
			t.Errorf("exponent %d: want ErrInvalidSSHKey, got %v", exponent, err)
		}
	}
}

func rsaLine(bits int) string {
	modulus := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	modulus.Add(modulus, big.NewInt(1))
	blob := ssh.Marshal(struct {
		Name string
		E    *big.Int
		N    *big.Int
	}{ssh.KeyAlgoRSA, big.NewInt(65537), modulus})
	return "ssh-rsa " + base64Std(blob)
}

func TestParseSSHPublicKeyRSASizeBounds(t *testing.T) {
	cases := map[int]bool{3071: false, 3072: true, 8192: true, 8193: false, 16384: false}
	for bits, accepted := range cases {
		_, err := ParseSSHPublicKey(rsaLine(bits))
		if accepted && err != nil {
			t.Errorf("%d bits: want accepted, got %v", bits, err)
		}
		if !accepted && !errors.Is(err, ErrInvalidSSHKey) {
			t.Errorf("%d bits: want ErrInvalidSSHKey, got %v", bits, err)
		}
	}
}

func TestParseSSHPublicKeyRefusesWebauthnSK(t *testing.T) {
	_, pub := newECDSAKey(t, elliptic.P256())
	line := "webauthn-sk-ecdsa-sha2-nistp256@openssh.com " + strings.Fields(authorizedLine(pub, ""))[1]
	if _, err := ParseSSHPublicKey(line); !errors.Is(err, ErrInvalidSSHKey) {
		t.Fatalf("want ErrInvalidSSHKey, got %v", err)
	}
}

func TestValidateSSHKeyNameRefusesFormatCharacters(t *testing.T) {
	for _, name := range []string{"evil\u202ename", "zero\u200bwidth", "bom\ufeffname", "isolate\u2066x", "line\u2028sep", "para\u2029sep"} {
		if _, err := ValidateSSHKeyName(name); !errors.Is(err, ErrInvalidSSHKey) {
			t.Errorf("name %q: want ErrInvalidSSHKey, got %v", name, err)
		}
	}
}
