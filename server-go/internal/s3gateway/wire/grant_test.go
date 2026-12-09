package wire

import (
	"testing"
	"time"
)

var (
	grantKey = []byte("plainly-fake-grant-key-for-tests")
	grantNow = time.Unix(1_700_000_000, 0)
)

func claims() GrantClaims {
	return GrantClaims{KeyID: "K1", Op: OpGetObject, Bucket: "photos", Subject: "a.txt", Expires: grantNow.Add(GrantTTL).Unix()}
}

func TestGrantOpensOnlyForTheExactClaimsBeforeExpiry(t *testing.T) {
	token := SealGrant(grantKey, claims())
	if err := OpenGrant(grantKey, token, claims(), grantNow); err != nil {
		t.Fatalf("exact claims: %v", err)
	}
	for name, mutate := range map[string]func(*GrantClaims){
		"another key": func(c *GrantClaims) { c.KeyID = "K2" }, "another op": func(c *GrantClaims) { c.Op = OpHeadObject },
		"another bucket": func(c *GrantClaims) { c.Bucket = "backups" }, "another object": func(c *GrantClaims) { c.Subject = "b.txt" },
	} {
		want := claims()
		mutate(&want)
		if OpenGrant(grantKey, token, want, grantNow) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if OpenGrant(grantKey, token, claims(), grantNow.Add(GrantTTL)) == nil {
		t.Error("an expired grant was accepted")
	}
}

func TestGrantRefusesForgeriesAndOtherKeys(t *testing.T) {
	token := SealGrant(grantKey, claims())
	if OpenGrant([]byte("another-fake-key"), token, claims(), grantNow) == nil {
		t.Error("a grant sealed by another key was accepted")
	}
	for _, bad := range []string{"", ".", "a.b", token + "0", token[:len(token)-1], "x" + token} {
		if OpenGrant(grantKey, bad, claims(), grantNow) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if OpenGrant(nil, token, claims(), grantNow) == nil {
		t.Error("an empty key opened a grant")
	}
}
