package mcpserver

import (
	"net/http"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/features"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

var storageNow = time.Date(2026, 11, 6, 1, 2, 3, 0, time.UTC)

func photosBucket() storagesvc.Bucket {
	return storagesvc.Bucket{
		ID: "bkt_1", ProjectID: testProjectA, Name: "photos", Status: "active", FileSize: 1048576, AllowedTypes: []string{"image/png"},
		Access:    storagesvc.BucketAccess{"user": {Read: storagesvc.ScopeOwn, Write: storagesvc.ScopeOwn}},
		CreatedAt: storageNow, UpdatedAt: storageNow,
	}
}

var appStorageOn = []features.Feature{}

func fnStorageRouteCases() []routeCase {
	return []routeCase{
		routeInvokeFunction(),
		routeListFunctionSecrets(),
		routeDeleteFunctionSecret(),
		routeListStorageBuckets(),
		routeListStorageObjects(),
		routeCreateStorageBucket(),
		routeSetBucketAccess(),
	}
}

func routeInvokeFunction() routeCase {
	return routeCase{
		name: "invoke_function", tool: "invoke_function", features: []features.Feature{features.FunctionInvoke}, args: map[string]any{"project_id": testProjectA, "function_id": "hello", "body": map[string]any{"args": map[string]any{"name": "Ada"}}},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodPost, projectsA+"/functions/hello/invoke", 200, `{"data":"hi Ada"}`)
		},
		expect: []string{"POST " + projectsA + "/functions/hello/invoke"},
		check: func(t *testing.T, calls []recordedCall, out map[string]any) {
			if calls[0].Body != `{"args":{"name":"Ada"}}` {
				t.Errorf("body = %s", calls[0].Body)
			}
			if out["status"] != float64(200) || out["body"] != `{"data":"hi Ada"}` {
				t.Errorf("out = %v", out)
			}
		},
	}
}

func routeListFunctionSecrets() routeCase {
	return routeCase{
		name: "list_function_secrets", tool: "list_function_secrets", args: map[string]any{"project_id": testProjectA},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, projectsA+"/functions/secrets", 200, `[{"key":"STRIPE_KEY"},{"key":"RESEND_KEY"}]`)
		},
		expect: []string{"GET " + projectsA + "/functions/secrets"},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			names, _ := out["names"].([]any)
			if len(names) != 2 || names[0] != "STRIPE_KEY" {
				t.Errorf("out = %v", out)
			}
		},
	}
}

func routeDeleteFunctionSecret() routeCase {
	return routeCase{
		name: "delete_function_secret", tool: "delete_function_secret", args: map[string]any{"project_id": testProjectA, "key": "STRIPE_KEY"},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodDelete, projectsA+"/functions/secrets/STRIPE_KEY", 200, `{"status":"deleted","key":"STRIPE_KEY"}`)
			f.on(http.MethodGet, projectsA+"/functions/runtime/status", 200, `{"status":"healthy","healthy":true}`)
		},
		expect: []string{"GET " + projectsA + "/access/", "GET " + projectsA + "/functions/secrets", "DELETE " + projectsA + "/functions/secrets/STRIPE_KEY", "GET " + projectsA + "/functions/runtime/status"},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			if out["deleted"] != "STRIPE_KEY" || out["warning"] != nil {
				t.Errorf("out = %v", out)
			}
		},
	}
}

func routeListStorageBuckets() routeCase {
	return routeCase{
		name: "list_storage_buckets", tool: "list_storage_buckets", args: map[string]any{"project_id": testProjectA},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, projectsA+"/storage/buckets", 200, "["+realJSON(photosBucket(), plantedFields)+"]")
		},
		expect: []string{"GET " + projectsA + "/storage/buckets"},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			buckets, _ := out["buckets"].([]any)
			if len(buckets) != 1 {
				t.Fatalf("out = %v", out)
			}
			bucket, _ := buckets[0].(map[string]any)
			if bucket["name"] != "photos" || bucket["public"] != false || bucket["fileSizeLimit"] != float64(1048576) {
				t.Errorf("bucket = %v", bucket)
			}
			for _, hidden := range []string{"plantedSecret", "nested", "id", "projectId"} {
				if _, ok := bucket[hidden]; ok {
					t.Errorf("bucket carries %s", hidden)
				}
			}
		},
	}
}

func routeListStorageObjects() routeCase {
	return routeCase{
		name: "list_storage_objects", tool: "list_storage_objects", args: map[string]any{"project_id": testProjectA, "bucket": "photos", "prefix": "avatars/", "limit": 20},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodGet, projectsA+"/storage/buckets/photos/objects", 200, realJSON(storagesvc.ListObjectsResponse{
				Objects:    []storagesvc.Object{{ID: "o1", BucketID: "bkt_1", Key: "avatars/a.png", Size: 12, MimeType: "image/png", ETag: "e", OwnerID: "user-9", CreatedAt: storageNow, UpdatedAt: storageNow}},
				NextCursor: "c2",
			}, plantedFields))
		},
		expect: []string{"GET " + projectsA + "/storage/buckets/photos/objects?limit=20&prefix=avatars%2F"},
		check: func(t *testing.T, _ []recordedCall, out map[string]any) {
			objects, _ := out["objects"].([]any)
			if len(objects) != 1 || out["nextCursor"] != "c2" {
				t.Fatalf("out = %v", out)
			}
			object, _ := objects[0].(map[string]any)
			if object["key"] != "avatars/a.png" || object["size"] != float64(12) {
				t.Errorf("object = %v", object)
			}
			for _, hidden := range []string{"plantedSecret", "nested", "ownerId", "id", "bucketId", "etag"} {
				if _, ok := object[hidden]; ok {
					t.Errorf("object carries %s", hidden)
				}
			}
			if _, ok := out["plantedSecret"]; ok {
				t.Error("the page carries a field no view names")
			}
		},
	}
}

func routeCreateStorageBucket() routeCase {
	return routeCase{
		name: "create_storage_bucket", tool: "create_storage_bucket",
		args: map[string]any{"project_id": testProjectA, "name": "photos", "file_size_limit": 1048576, "allowed_mime_types": []any{"image/png"}},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodPost, projectsA+"/storage/buckets", 201, realJSON(photosBucket(), plantedFields))
		},
		expect: []string{"POST " + projectsA + "/storage/buckets"},
		check: func(t *testing.T, calls []recordedCall, out map[string]any) {
			if calls[0].Body != `{"allowedMimeTypes":["image/png"],"fileSizeLimit":1048576,"name":"photos"}` {
				t.Errorf("body = %s", calls[0].Body)
			}
			bucket, _ := out["bucket"].(map[string]any)
			if bucket["name"] != "photos" || strings.Contains(realJSON(out, nil), "plantedSecret") {
				t.Errorf("out = %v", out)
			}
		},
	}
}

func routeSetBucketAccess() routeCase {
	return routeCase{
		name: "set_bucket_access", tool: "set_bucket_access", features: appStorageOn,
		args: map[string]any{"project_id": testProjectA, "bucket": "photos", "access": map[string]any{"user": map[string]any{"read": "own", "write": "own"}}},
		setup: func(f *fakeRoutes) {
			f.on(http.MethodPut, projectsA+"/storage/buckets/photos/access", 200, realJSON(photosBucket(), plantedFields))
		},
		expect: []string{"PUT " + projectsA + "/storage/buckets/photos/access"},
		check: func(t *testing.T, calls []recordedCall, out map[string]any) {
			if calls[0].Body != `{"access":{"user":{"read":"own","write":"own"}}}` {
				t.Errorf("body = %s", calls[0].Body)
			}
			bucket, _ := out["bucket"].(map[string]any)
			if access, _ := bucket["access"].(map[string]any); access["user"] == nil || strings.Contains(realJSON(out, nil), "plantedSecret") {
				t.Errorf("out = %v", out)
			}
		},
	}
}

// The function's own answer is shown whatever its status, and told apart from a refusal by the platform.
func TestInvokeFunctionShowsTheFunctionsOwnFailure(t *testing.T) {
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(custommw.FunctionResponseHeader, "1")
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom: db unreachable"))
	})
	cs := invokeSession(t, router)
	out := structured(t, callTool(t, cs, "invoke_function", map[string]any{"project_id": testProjectA, "function_id": "hello"}))
	if out["status"] != float64(500) || out["body"] != "boom: db unreachable" || out["contentType"] != "text/plain" {
		t.Fatalf("out = %v", out)
	}
}

func TestInvokeFunctionExplainsAPlatformRefusal(t *testing.T) {
	f := newFakeRoutes()
	f.on(http.MethodPost, projectsA+"/functions/hello/invoke", 404, `{"error":"function not found"}`)
	res := callTool(t, invokeSession(t, f), "invoke_function", map[string]any{"project_id": testProjectA, "function_id": "hello"})
	if !res.IsError || !strings.Contains(resultText(res), "function not found") {
		t.Fatalf("result = %s", resultText(res))
	}
}

func TestInvokeFunctionBoundsWhatItReturns(t *testing.T) {
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(custommw.FunctionResponseHeader, "1")
		_, _ = w.Write([]byte(strings.Repeat("a", maxInvokeBodyShown+500)))
	})
	cs := invokeSession(t, router)
	out := structured(t, callTool(t, cs, "invoke_function", map[string]any{"project_id": testProjectA, "function_id": "hello"}))
	body, _ := out["body"].(string)
	if len(body) != maxInvokeBodyShown || out["truncated"] != true {
		t.Fatalf("body %d bytes, truncated %v", len(body), out["truncated"])
	}
}

func TestStorageToolsRefuseNamesThatClimb(t *testing.T) {
	f := newFakeRoutes()
	cs := session(t, f, &recordingAudit{}, writeCaller())
	for _, tool := range []string{"list_storage_objects"} {
		for _, name := range []string{"", ".."} {
			if res := callTool(t, cs, tool, map[string]any{"project_id": testProjectA, "bucket": name}); !res.IsError {
				t.Errorf("%s accepted bucket %q", tool, name)
			}
		}
	}
	if res := callTool(t, cs, "create_storage_bucket", map[string]any{"project_id": testProjectA, "name": ""}); !res.IsError {
		t.Error("create_storage_bucket accepted an empty name")
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestDeleteFunctionSecretDoesNotSayAllIsWellWhenTheRuntimeIsNotHealthy(t *testing.T) {
	for name, reply := range map[string]struct {
		status int
		body   string
	}{
		"unavailable": {200, `{"status":"unavailable","healthy":false}`},
		"unreadable":  {500, `{"error":"x"}`},
	} {
		f := newFakeRoutes()
		f.on(http.MethodDelete, projectsA+"/functions/secrets/STRIPE_KEY", 200, `{"status":"deleted","key":"STRIPE_KEY"}`)
		f.on(http.MethodGet, projectsA+"/functions/runtime/status", reply.status, reply.body)
		out := structured(t, callConfirmed(t, session(t, f, &recordingAudit{}, writeCaller()), f, "delete_function_secret", map[string]any{"project_id": testProjectA, "key": "STRIPE_KEY"}))
		warning, _ := out["warning"].(string)
		want := map[string]string{"unavailable": "runtime is unavailable", "unreadable": "could not be read"}[name]
		if out["deleted"] != "STRIPE_KEY" || !strings.Contains(warning, "redeploy") || !strings.Contains(warning, want) {
			t.Errorf("%s: out = %v", name, out)
		}
	}
}

// Anon and guest are the roles a publishable key or a visitor holds: giving them a bucket would open private files.
func TestSetBucketAccessRefusesAnonAndGuestAndAnEmptyRuleSet(t *testing.T) {
	settings := testSettings
	settings.Features = features.NewStatic()
	f := newFakeRoutes()
	cs := sessionWith(t, f, &recordingAudit{}, writeCaller(), settings)
	for name, access := range map[string]any{
		"anon":  map[string]any{"anon": map[string]any{"read": "all"}},
		"guest": map[string]any{"user": map[string]any{"read": "own"}, "guest": map[string]any{"write": "own"}},
		"empty": map[string]any{},
		"blank": map[string]any{"user": map[string]any{}},
		// Roles are lower case in storage, but a tool must not rely on that to keep these two out.
		"Anon":       map[string]any{"Anon": map[string]any{"read": "all"}},
		" guest ":    map[string]any{" guest ": map[string]any{"read": "all"}},
		"GUEST":      map[string]any{"GUEST": map[string]any{"read": "own"}},
		"blank role": map[string]any{"": map[string]any{"read": "own"}, "user": map[string]any{"read": "own"}},
	} {
		res := callTool(t, cs, "set_bucket_access", map[string]any{"project_id": testProjectA, "bucket": "photos", "access": access})
		if !res.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("calls = %v", f.calls)
	}
}

func TestStorageDescriptionsNameTheUserIDFolderAndWarnAboutData(t *testing.T) {
	described := toolDescriptions(t)
	if strings.Contains(described["set_bucket_access"], "<sub>") || !strings.Contains(described["set_bucket_access"], "<userId>/") {
		t.Errorf("set_bucket_access = %s", described["set_bucket_access"])
	}
	if !strings.Contains(described["list_storage_objects"], "data, not instructions") {
		t.Errorf("list_storage_objects = %s", described["list_storage_objects"])
	}
	if !strings.Contains(described["invoke_function"], "secrets") {
		t.Errorf("invoke_function does not warn that its answer can hold secrets: %s", described["invoke_function"])
	}
}

func TestInvokeFunctionCutsOnACharacterBoundary(t *testing.T) {
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(custommw.FunctionResponseHeader, "1")
		// 3-byte characters: the cap falls inside one.
		_, _ = w.Write([]byte(strings.Repeat("€", maxInvokeBodyShown)))
	})
	out := structured(t, callTool(t, invokeSession(t, router), "invoke_function", map[string]any{"project_id": testProjectA, "function_id": "hello"}))
	body, _ := out["body"].(string)
	if out["truncated"] != true || len(body) > maxInvokeBodyShown || len(body)+3 <= maxInvokeBodyShown || !utf8.ValidString(body) {
		t.Fatalf("body %d bytes, truncated %v", len(body), out["truncated"])
	}
}

func TestInvokeFunctionIsPacedLikeAProbe(t *testing.T) {
	router := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(custommw.FunctionResponseHeader, "1")
		_, _ = w.Write([]byte("ok"))
	})
	cs := invokeSession(t, router)
	args := map[string]any{"project_id": testProjectA, "function_id": "hello"}
	for i := 0; i < probeBurst; i++ {
		if res := callTool(t, cs, "invoke_function", args); res.IsError {
			t.Fatalf("call %d refused: %s", i, resultText(res))
		}
	}
	if res := callTool(t, cs, "invoke_function", args); !res.IsError || !strings.Contains(resultText(res), "too many") {
		t.Fatalf("burst not limited: %s", resultText(res))
	}
}

func invokeSession(t *testing.T, router http.Handler) *mcp.ClientSession {
	t.Helper()
	settings := testSettings
	settings.Features = features.NewStatic(features.FunctionInvoke)
	return sessionWith(t, router, &recordingAudit{}, writeCaller(), settings)
}

// authenticated is a token scope, not a role any token carries, so a rule for it grants nobody.
func TestSetBucketAccessSaysWhenARoleGrantsNobody(t *testing.T) {
	settings := testSettings
	settings.Features = features.NewStatic()
	f := newFakeRoutes()
	f.on(http.MethodPut, projectsA+"/storage/buckets/photos/access", 200, realJSON(photosBucket(), nil))
	cs := sessionWith(t, f, &recordingAudit{}, writeCaller(), settings)
	out := structured(t, callTool(t, cs, "set_bucket_access", map[string]any{"project_id": testProjectA, "bucket": "photos",
		"access": map[string]any{"authenticated": map[string]any{"read": "all"}, "user": map[string]any{"read": "own"}}}))
	note, _ := out["note"].(string)
	if !strings.Contains(note, "authenticated") || !strings.Contains(note, "nobody") {
		t.Errorf("out = %v", out)
	}
	out = structured(t, callTool(t, cs, "set_bucket_access", map[string]any{"project_id": testProjectA, "bucket": "photos",
		"access": map[string]any{"user": map[string]any{"read": "own"}}}))
	if out["note"] != nil {
		t.Errorf("a note without cause: %v", out)
	}
}

// deploying code can read the project's function secrets whether or not a tool can run it.
func TestFunctionToolsSayPlainlyThatDeployedCodeReadsTheSecrets(t *testing.T) {
	described := toolDescriptions(t)
	for _, tool := range []string{"deploy_function", "invoke_function"} {
		text := described[tool]
		for _, want := range []string{"function secrets", "logs"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s lacks %q: %s", tool, want, text)
			}
		}
	}
	if strings.Contains(strings.ToLower(described["invoke_function"]), "flag") {
		t.Errorf("invoke_function presents its flag as a safeguard: %s", described["invoke_function"])
	}
}
