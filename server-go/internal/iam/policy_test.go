package iam

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestCompiledPolicyIsReusedPerVersion(t *testing.T) {
	cache := NewCache(8)
	var loads int
	load := func(document string) func() ([]byte, error) {
		return func() ([]byte, error) { loads++; return []byte(document), nil }
	}
	first, err := cache.Get("pol-1", 1, load(allowAppDeploy))
	if err != nil {
		t.Fatal(err)
	}
	again, err := cache.Get("pol-1", 1, load(allowEverything))
	if err != nil || again != first || loads != 1 {
		t.Fatalf("the same (id, version) was compiled again: loads=%d err=%v", loads, err)
	}
	next, err := cache.Get("pol-1", 2, load(denyAllApp))
	if err != nil || next == first || next.Version() != 2 || next.ID() != "pol-1" {
		t.Fatalf("a new version shared the old form: %+v err=%v", next, err)
	}
	other, err := cache.Get("pol-2", 1, load(denyAllApp))
	if err != nil || other == first || other == next || other.ID() != "pol-2" {
		t.Fatalf("another id shared a form: %+v err=%v", other, err)
	}
	if allowed(wide(other), "app:Deploy", "project/prj-a/app/x") {
		t.Error("pol-2 decided with another policy's statements")
	}
}

func TestCacheRefusesBadKeysAndBadDocuments(t *testing.T) {
	cache := NewCache(2)
	good := func() ([]byte, error) { return []byte(allowAppDeploy), nil }
	for _, key := range []struct {
		id      string
		version int
	}{{"", 1}, {"pol/1", 1}, {"pol-1", 0}, {"pol-1", -1}, {"ViewerAccess", 1}, {"OwnerAccess", 7}} {
		if _, err := cache.Get(key.id, key.version, good); err == nil {
			t.Errorf("key %+v accepted", key)
		}
	}
	if _, err := cache.Get("pol-1", 1, nil); err == nil {
		t.Error("a nil loader was accepted")
	}
	if _, err := cache.Get("pol-1", 1, func() ([]byte, error) { return []byte(`{"version":9}`), nil }); err == nil {
		t.Error("a bad document was compiled")
	}
	if cache.Len() != 0 {
		t.Error("a failure was cached")
	}
}

func TestCacheStaysBounded(t *testing.T) {
	cache := NewCache(4)
	for version := 1; version <= 50; version++ {
		policy, err := cache.Get("pol-1", version, func() ([]byte, error) { return []byte(allowAppDeploy), nil })
		if err != nil || policy.Version() != version {
			t.Fatalf("version %d: %v", version, err)
		}
		if cache.Len() > 4 {
			t.Fatalf("cache grew to %d", cache.Len())
		}
	}
}

func TestCompiledPolicyIsSafeToShare(t *testing.T) {
	cache := NewCache(4)
	var wg sync.WaitGroup
	var wrong atomic.Int32
	for worker := 0; worker < 16; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				version := 1 + i%6
				policy, err := cache.Get("pol-1", version, func() ([]byte, error) { return []byte(allowAppDeploy), nil })
				if err != nil || policy.Version() != version {
					wrong.Add(1)
					continue
				}
				if !allowed(wide(policy), "app:Deploy", "project/prj-a/app/x") || allowed(wide(policy), "app:Delete", "project/prj-a/app/x") {
					wrong.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if wrong.Load() != 0 {
		t.Errorf("%d wrong answers under concurrent use", wrong.Load())
	}
}

func TestCompiledPolicyDoesNotFollowItsSourceDocument(t *testing.T) {
	doc, err := ParseDocument([]byte(allowAppDeploy))
	if err != nil {
		t.Fatal(err)
	}
	policy, err := Compile("pol-1", 1, doc)
	if err != nil {
		t.Fatal(err)
	}
	doc.Statements[0].Effect = Deny
	doc.Statements[0].Actions[0] = "app:Delete"
	if !allowed(wide(policy), "app:Deploy", "project/prj-a/app/x") {
		t.Error("editing the source document changed a compiled policy")
	}
	copyOut := policy.Document()
	copyOut.Statements[0].Effect = Deny
	if !allowed(wide(policy), "app:Deploy", "project/prj-a/app/x") {
		t.Error("editing the document handed out changed a compiled policy")
	}
}

func TestDenyBearingIsFixedAtCreation(t *testing.T) {
	plain := mustPolicy(t, "pol-1", allowAppDeploy)
	denying := mustPolicy(t, "pol-2", denyAllApp)
	if plain.DenyBearing() || !denying.DenyBearing() {
		t.Fatalf("deny-bearing: plain=%v denying=%v", plain.DenyBearing(), denying.DenyBearing())
	}
	withDeny, _ := ParseDocument([]byte(denyAllApp))
	if _, err := plain.Revise(2, withDeny); err == nil {
		t.Error("an edit added a deny to a policy created without one")
	}
	withoutDeny, _ := ParseDocument([]byte(allowAppDeploy))
	if _, err := denying.Revise(2, withoutDeny); err == nil {
		t.Error("an edit removed the last deny of a deny-bearing policy")
	}
	narrower, _ := ParseDocument([]byte(`{"version":1,"statements":[{"effect":"deny","actions":["app:Delete"],"resources":["*"]}]}`))
	revised, err := denying.Revise(2, narrower)
	if err != nil || !revised.DenyBearing() || revised.Version() != 2 || revised.ID() != "pol-2" {
		t.Errorf("a deny-keeping edit: %+v %v", revised, err)
	}
	if _, err := denying.Revise(1, narrower); err == nil {
		t.Error("a revision did not raise the version")
	}
	if _, err := denying.Revise(2, Document{}); err == nil {
		t.Error("an invalid revision was accepted")
	}
	if denying.Version() != 1 || !allowed(wide(plain), "app:Deploy", "project/prj-a/app/x") {
		t.Error("revising changed the original")
	}
}
