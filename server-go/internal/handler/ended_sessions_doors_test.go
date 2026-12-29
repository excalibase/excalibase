package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// The storage routes and the function gate with the verifier they run with (EXC-1325): before the sign-in ends,
// after it, and another sign-in.
func TestAnEndedSignInIsRefusedByEveryStorageRouteAndTheFunctionGate(t *testing.T) {
	v, priv := setupVaultWithSigningKey(t)
	h := NewFunctionHandler(nil, nil, nil, nil, nil, "")
	h.SetVault(v)
	h.SetAudienceRequirement(true, "excalibase:")
	list := revokedkeys.New(&revokedRows{}, time.Hour)
	h.SetRevokedKeys(list)
	svc := storagesvc.NewServiceWithObjectStore(newInMemoryBucketStoreForTest(), newFakeObjectStoreForTest(), nil)
	if _, err := svc.CreateBucket(context.Background(), appProject, storagesvc.CreateBucketRequest{Name: "files", Access: ownFolderAccess}); err != nil {
		t.Fatal(err)
	}
	storage := NewEndUserStorageHandler(NewStorageHandler(svc, nil), h, &fakeCorsStore{origins: map[string][]string{}})
	r := chi.NewRouter()
	r.Route("/storage/v1/{projectId}", storage.Routes)
	token := func(id string) string {
		return signES256(t, priv, jwt.MapClaims{"projectId": appProject, "role": "authenticated", "userId": float64(7), "sub": "7", "session_id": id,
			"aud": []string{"excalibase:" + appProject}, "iat": float64(time.Now().Unix()), "exp": float64(time.Now().Add(time.Hour).Unix())})
	}
	ask := func(method, path, tok string) (int, string) {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	function := func(tok string) (bool, int) {
		req := httptest.NewRequest("POST", "/", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		return h.enforceJWT(rec, req, appProject), rec.Code
	}
	old, fresh := token(endedSignIn), token("0c9a9a1e-1111-4222-8333-444455556666")
	if c, b := ask("GET", appBucketPath+"/objects", old); c != 200 {
		t.Fatalf("before: %d %s", c, b)
	}
	if ok, _ := function(old); !ok {
		t.Fatal("function before")
	}
	if err := list.EndSessions(context.Background(), appProject, []string{endedSignIn}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, d := range [][2]string{{"GET", "/objects"}, {"POST", "/upload-url"}, {"POST", "/confirm-upload"}, {"GET", "/download-url/7/a"}, {"DELETE", "/objects/7/a"}} {
		c, _ := ask(d[0], appBucketPath+d[1], old)
		if c != http.StatusUnauthorized {
			t.Errorf("%v: %d", d, c)
		}
	}
	if ok, c := function(old); ok || c != 401 {
		t.Errorf("function %v %d", ok, c)
	}
	if c, _ := ask("GET", appBucketPath+"/objects", fresh); c != 200 {
		t.Errorf("new sign-in %d", c)
	}
	if ok, _ := function(fresh); !ok {
		t.Error("function new sign-in")
	}
}
