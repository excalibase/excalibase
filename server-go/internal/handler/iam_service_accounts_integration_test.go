//go:build integration

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const accountsDir = "/iam/service-accounts/"

func (o *iamOrg) createAccount(name, as string) string {
	o.t.Helper()
	w := o.call("POST", accountsDir, `{"name":"`+name+`"}`, as)
	wantCode(o.t, "create account "+name, w, http.StatusCreated)
	var created struct{ ID string }
	if err := json.NewDecoder(w.Body).Decode(&created); err != nil {
		o.t.Fatal(err)
	}
	return created.ID
}

func TestServiceAccountRoutesNeedTheirActions(t *testing.T) {
	o := newIAMOrg(t)
	body := `{"name":"deployer"}`
	wantCode(t, "create by a developer", o.call("POST", accountsDir, body, testDaveID), http.StatusForbidden)
	wantCode(t, "create by an outsider", o.call("POST", accountsDir, body, testFrankID), http.StatusNotFound)
	wantCode(t, "list by a developer", o.call("GET", accountsDir, "", testDaveID), http.StatusForbidden)
	id := o.createAccount("deployer", testBobID)
	wantCode(t, "a second account of the name", o.call("POST", accountsDir, body, testBobID), http.StatusConflict)
	wantCode(t, "a bad name", o.call("POST", accountsDir, `{"name":"Bad Name"}`, testBobID), http.StatusBadRequest)
	wantCode(t, "get", o.call("GET", accountsDir+id, "", testBobID), http.StatusOK)
	wantCode(t, "get an unknown account", o.call("GET", accountsDir+"sa-nothere", "", testBobID), http.StatusNotFound)
	wantCode(t, "disable", o.call("POST", accountsDir+id+"/disable", "", testBobID), http.StatusNoContent)
	wantCode(t, "a key for a disabled account", o.call("POST", accountsDir+id+"/keys/", "", testBobID), http.StatusConflict)
	wantCode(t, "enable", o.call("POST", accountsDir+id+"/enable", "", testBobID), http.StatusNoContent)
	wantCode(t, "delete by a developer", o.call("DELETE", accountsDir+id, "", testDaveID), http.StatusForbidden)
	wantCode(t, "delete", o.call("DELETE", accountsDir+id, "", testBobID), http.StatusNoContent)
	wantCode(t, "get after delete", o.call("GET", accountsDir+id, "", testBobID), http.StatusNotFound)
}

// The secret is in the answer that creates the key and nowhere after it.
func TestAServiceAccountKeySecretIsShownOnce(t *testing.T) {
	o := newIAMOrg(t)
	id := o.createAccount("deployer", testBobID)
	created := o.call("POST", accountsDir+id+"/keys/", `{"name":"ci","expiresInDays":30}`, testBobID)
	wantCode(t, "create key", created, http.StatusCreated)
	var key struct {
		KeyID  string `json:"keyId"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &key); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key.Secret, "EXSK") || !strings.HasPrefix(key.Secret, key.KeyID+".") {
		t.Fatalf("the answer does not carry the key to present: %s", created.Body.String())
	}
	if created.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the secret may be cached: %q", created.Header().Get("Cache-Control"))
	}
	secret := key.Secret[strings.Index(key.Secret, ".")+1:]
	for name, path := range map[string]string{"keys": accountsDir + id + "/keys/", "account": accountsDir + id, "accounts": accountsDir} {
		w := o.call("GET", path, "", testBobID)
		wantCode(t, "read "+name, w, http.StatusOK)
		if strings.Contains(w.Body.String(), secret) || strings.Contains(strings.ToLower(w.Body.String()), "secret") {
			t.Errorf("reading %s shows a secret: %s", name, w.Body.String())
		}
	}
	wantCode(t, "revoke", o.call("DELETE", accountsDir+id+"/keys/"+key.KeyID, "", testBobID), http.StatusNoContent)
	wantCode(t, "revoke again", o.call("DELETE", accountsDir+id+"/keys/"+key.KeyID, "", testBobID), http.StatusNoContent)
	wantCode(t, "revoke an unknown key", o.call("DELETE", accountsDir+id+"/keys/EXSKunknown", "", testBobID), http.StatusNotFound)
}

func TestAServiceAccountKeyLivesAtMostAYearAndAccountsHoldTwo(t *testing.T) {
	o := newIAMOrg(t)
	id := o.createAccount("deployer", testBobID)
	keys := accountsDir + id + "/keys/"
	wantCode(t, "a year and a day", o.call("POST", keys, `{"expiresInDays":366}`, testBobID), http.StatusBadRequest)
	wantCode(t, "no days", o.call("POST", keys, `{"expiresInDays":0}`, testBobID), http.StatusBadRequest)
	wantCode(t, "a year", o.call("POST", keys, `{"expiresInDays":365}`, testBobID), http.StatusCreated)
	wantCode(t, "the default", o.call("POST", keys, "", testBobID), http.StatusCreated)
	wantCode(t, "a third", o.call("POST", keys, "", testBobID), http.StatusConflict)
}

func TestAnAdminCannotMakeAKeyForAnAccountThatHoldsMore(t *testing.T) {
	o := newIAMOrg(t)
	id := o.createAccount("almighty", testAliceID)
	wantCode(t, "owner gives OwnerAccess", o.call("POST", accountsDir+id+"/policies/", `{"policy":"OwnerAccess","scope":"*"}`, testAliceID), http.StatusNoContent)
	keys := accountsDir + id + "/keys/"
	wantCode(t, "admin makes a key", o.call("POST", keys, "", testBobID), http.StatusForbidden)
	wantCode(t, "admin deletes it", o.call("DELETE", accountsDir+id, "", testBobID), http.StatusForbidden)
	wantCode(t, "admin disables it", o.call("POST", accountsDir+id+"/disable", "", testBobID), http.StatusForbidden)
	wantCode(t, "owner makes a key", o.call("POST", keys, "", testAliceID), http.StatusCreated)
}

func TestAccountPoliciesFollowTheContainmentAndDenyRules(t *testing.T) {
	o := newIAMOrg(t)
	id := o.createAccount("deployer", testBobID)
	base := accountsDir + id + "/policies/"
	beyond := o.createPolicy("beyond", iamSelfGet, testAliceID)
	deny := o.createPolicy("denier", iamDeployDeny, testAliceID)
	attach := func(policy, as string) *httptest.ResponseRecorder {
		return o.call("POST", base, `{"policy":"`+policy+`",`+iamScopeAll+`}`, as)
	}
	wantCode(t, "admin gives more than they hold", attach(beyond, testBobID), http.StatusForbidden)
	wantCode(t, "admin gives OwnerAccess", attach("OwnerAccess", testBobID), http.StatusForbidden)
	wantCode(t, "developer attaches", attach("ViewerAccess", testDaveID), http.StatusForbidden)
	wantCode(t, "admin gives ViewerAccess", attach("ViewerAccess", testBobID), http.StatusNoContent)
	wantCode(t, "the same again", attach("ViewerAccess", testBobID), http.StatusConflict)
	wantCode(t, "owner gives a deny", attach(deny, testAliceID), http.StatusNoContent)
	wantCode(t, "admin lifts the deny", o.call("DELETE", base+deny+"?scope=*", "", testBobID), http.StatusForbidden)
	listed := o.call("GET", base, "", testBobID)
	wantCode(t, "list", listed, http.StatusOK)
	if !strings.Contains(listed.Body.String(), deny) || !strings.Contains(listed.Body.String(), "ViewerAccess") {
		t.Errorf("list = %s", listed.Body.String())
	}
	wantCode(t, "owner lifts the deny", o.call("DELETE", base+deny+"?scope=*", "", testAliceID), http.StatusNoContent)
	wantCode(t, "detach without a scope", o.call("DELETE", base+"ViewerAccess", "", testBobID), http.StatusBadRequest)
}
