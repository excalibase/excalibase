package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/totp"
)

func (f *mfaFixture) regenerate(password, field, value string) *httptest.ResponseRecorder {
	return f.call(http.MethodPost, recoveryCodesPath, f.session, `{"password":"`+password+`","`+field+`":"`+value+`"}`)
}

func TestStudioRecoveryCodesRegenerateReplacesTheOldOnes(t *testing.T) {
	cheapPasswords(t)
	f := newAccountSecurityFixture(t)
	secret, old := f.enrol(t)
	code, _ := totp.Code(secret, f.clock)

	w := f.regenerate(f.password, "code", code)
	if w.Code != http.StatusOK {
		t.Fatalf("regenerate: %d %s", w.Code, w.Body.String())
	}
	var fresh []string
	for _, c := range decodeMFABody(t, w)["recoveryCodes"].([]any) {
		fresh = append(fresh, c.(string))
	}
	if len(fresh) != studioMFARecoveryN {
		t.Fatalf("want %d new codes, got %v", studioMFARecoveryN, fresh)
	}
	for _, c := range fresh {
		if f.store.codes[mfaUserID][hashRecovery(mfaUserID, c)] {
			t.Fatal("new codes start unused")
		}
		if _, plain := f.store.codes[mfaUserID][c]; plain {
			t.Fatal("codes are stored hashed")
		}
	}
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", old[0]); w.Code != http.StatusUnauthorized {
		t.Fatalf("an old code must be dead: %d", w.Code)
	}
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", fresh[0]); w.Code != http.StatusOK {
		t.Fatalf("a new code works: %d %s", w.Code, w.Body.String())
	}
	if !hasAudit(f.audit, auditActionStudioMFARegenerate, mfaUserID) {
		t.Fatalf("a regeneration is audited: %+v", f.audit.entries)
	}
}

func TestStudioRecoveryCodesRegenerateNeedsThePasswordAndAnAppCode(t *testing.T) {
	cheapPasswords(t)
	f := newAccountSecurityFixture(t)
	secret, old := f.enrol(t)
	code, _ := totp.Code(secret, f.clock)

	cases := []struct {
		name, password, field, value string
		want                         int
	}{
		{"no code", f.password, "code", "", http.StatusBadRequest},
		{"a recovery code instead of the app", f.password, "recoveryCode", old[0], http.StatusBadRequest},
		{"wrong password", "not-the-password", "code", code, http.StatusForbidden},
		{"wrong code", f.password, "code", "000000", http.StatusBadRequest},
	}
	for _, c := range cases {
		if w := f.regenerate(c.password, c.field, c.value); w.Code != c.want {
			t.Fatalf("%s: want %d, got %d %s", c.name, c.want, w.Code, w.Body.String())
		}
	}
	both := `{"password":"` + f.password + `","code":"` + code + `","recoveryCode":"` + old[0] + `"}`
	if w := f.call(http.MethodPost, recoveryCodesPath, f.session, both); w.Code != http.StatusBadRequest {
		t.Fatalf("an app code with a recovery code beside it is ambiguous: %d", w.Code)
	}
	if used := f.store.codes[mfaUserID][hashRecovery(mfaUserID, old[0])]; used {
		t.Fatal("a refused regeneration must not spend a recovery code")
	}
	if left := len(f.store.codes[mfaUserID]); left != studioMFARecoveryN {
		t.Fatalf("a refused regeneration changes no code: %d", left)
	}
	if f.store.factors[mfaUserID].Failures != 0 {
		t.Fatal("a wrong code on the account page must not count toward the sign-in lock")
	}
	counted, err := f.h.auth.rateCounter.Peek(context.Background(), "loginguard|"+studioMFASessionKey(mfaUserID), studioMFAMaxFailures, studioMFALockFor)
	if err != nil || counted.Hits != 1 {
		t.Fatalf("a wrong code is counted toward the account pages' limit: %d %v", counted.Hits, err)
	}
}

func TestStudioRecoveryCodesRegenerateNeedsTheSecondStepOn(t *testing.T) {
	f := newAccountSecurityFixture(t)
	if w := f.regenerate(f.password, "code", "123456"); w.Code != http.StatusConflict {
		t.Fatalf("no second step, no codes: %d %s", w.Code, w.Body.String())
	}
}

func TestStudioRecoveryCodesRegenerateRespectsTheLock(t *testing.T) {
	cheapPasswords(t)
	f := newAccountSecurityFixture(t)
	secret, _ := f.enrol(t)
	for range studioMFAMaxFailures {
		f.regenerate(f.password, "code", "000000")
	}
	code, _ := totp.Code(secret, f.clock)
	if w := f.regenerate(f.password, "code", code); w.Code != http.StatusTooManyRequests {
		t.Fatalf("a locked factor refuses even a right code: %d", w.Code)
	}
}

func TestStudioMFAStatusCountsTheRecoveryCodesLeft(t *testing.T) {
	f := newAccountSecurityFixture(t)
	_, codes := f.enrol(t)
	f.secondStep(f.passwordStep(t), "recoveryCode", codes[0])
	f.clock = f.clock.Add(time.Minute)
	body := decodeMFABody(t, f.call(http.MethodGet, mfaStatus+"/", f.session, ""))
	if body["enabled"] != true || body["recoveryCodesLeft"] != float64(studioMFARecoveryN-1) {
		t.Fatalf("status: %v", body)
	}
}
