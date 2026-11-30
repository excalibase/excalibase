package auth

import (
	"strings"
	"testing"
)

const testKeyPrefixLen = len(AccessKeyPrefix)

func TestGenerateAccessKey_ShapeAndUniqueness(t *testing.T) {
	first, err := GenerateAccessKey()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	second, err := GenerateAccessKey()
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if !strings.HasPrefix(first.KeyID, AccessKeyPrefix) || len(first.KeyID) != testKeyPrefixLen+accessKeyIDChars {
		t.Fatalf("key id %q is not EXCK plus %d chars", first.KeyID, accessKeyIDChars)
	}
	if len(first.Secret) != accessKeySecretChars {
		t.Fatalf("secret is %d chars, want %d", len(first.Secret), accessKeySecretChars)
	}
	if first.Raw != first.KeyID+"."+first.Secret {
		t.Fatalf("raw %q is not id.secret", first.Raw)
	}
	if first.KeyID == second.KeyID || first.Secret == second.Secret {
		t.Fatal("two generated keys collided")
	}
}

func TestParseAccessKey_RoundTrip(t *testing.T) {
	key, _ := GenerateAccessKey()
	id, secret, ok := ParseAccessKey(key.Raw)
	if !ok || id != key.KeyID || secret != key.Secret {
		t.Fatalf("round trip failed: %q %q %v", id, secret, ok)
	}
}

func TestParseAccessKey_RejectsMalformed(t *testing.T) {
	key, _ := GenerateAccessKey()
	cases := map[string]string{
		"empty":            "",
		"legacy token":     GenerateToken(),
		"no separator":     key.KeyID + key.Secret,
		"short secret":     key.KeyID + "." + key.Secret[:10],
		"long secret":      key.Raw + "A",
		"short id":         AccessKeyPrefix + "ABC." + key.Secret,
		"wrong prefix":     "EXCX" + strings.TrimPrefix(key.KeyID, AccessKeyPrefix) + "." + key.Secret,
		"lowercase id":     strings.ToLower(key.KeyID) + "." + key.Secret,
		"secret has space": key.KeyID + "." + key.Secret[:20] + " " + key.Secret[21:],
		"two separators":   key.KeyID + "." + key.Secret[:20] + "." + key.Secret[21:],
	}
	for name, raw := range cases {
		if _, _, ok := ParseAccessKey(raw); ok {
			t.Errorf("%s: %q parsed as an access key", name, raw)
		}
	}
}

func TestVerifyAccessKeySecret(t *testing.T) {
	key, _ := GenerateAccessKey()
	stored := HashAccessKeySecret(key.Secret)
	if !VerifyAccessKeySecret(key.Secret, stored) {
		t.Fatal("the right secret was refused")
	}
	other, _ := GenerateAccessKey()
	if VerifyAccessKeySecret(other.Secret, stored) {
		t.Fatal("another key's secret was accepted")
	}
	if VerifyAccessKeySecret(key.Secret, "") {
		t.Fatal("an empty stored hash accepted a secret")
	}
	if VerifyAccessKeySecret(key.Secret, strings.ToUpper(stored)+"0") {
		t.Fatal("a malformed stored hash accepted a secret")
	}
}

func TestHashAccessKeySecret_IsNotPlainSHA256OfSecret(t *testing.T) {
	key, _ := GenerateAccessKey()
	if HashAccessKeySecret(key.Secret) == HashToken(key.Secret) {
		t.Fatal("the secret hash lacks domain separation from a legacy token hash")
	}
	if strings.Contains(HashAccessKeySecret(key.Secret), key.Secret) {
		t.Fatal("hash leaks the secret")
	}
}
