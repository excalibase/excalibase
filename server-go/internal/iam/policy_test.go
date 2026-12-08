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
	first, err := cache.Get("org-a", "pol-1", 1, false, load(allowAppDeploy))
	if err != nil {
		t.Fatal(err)
	}
	again, err := cache.Get("org-a", "pol-1", 1, false, load(allowEverything))
	if err != nil || again != first || loads != 1 {
		t.Fatalf("the same (id, version) was compiled again: loads=%d err=%v", loads, err)
	}
	next, err := cache.Get("org-a", "pol-1", 2, true, load(denyAllApp))
	if err != nil || next == first || next.Version() != 2 || next.ID() != "pol-1" {
		t.Fatalf("a new version shared the old form: %+v err=%v", next, err)
	}
	other, err := cache.Get("org-a", "pol-2", 1, true, load(denyAllApp))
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
		if _, err := cache.Get("org-a", key.id, key.version, false, good); err == nil {
			t.Errorf("key %+v accepted", key)
		}
	}
	if _, err := cache.Get("org-a", "pol-1", 1, false, nil); err == nil {
		t.Error("a nil loader was accepted")
	}
	if _, err := cache.Get("org-a", "pol-1", 1, false, func() ([]byte, error) { return []byte(`{"version":9}`), nil }); err == nil {
		t.Error("a bad document was compiled")
	}
	if cache.Len() != 0 {
		t.Error("a failure was cached")
	}
}

func TestCacheStaysBounded(t *testing.T) {
	cache := NewCache(4)
	for version := 1; version <= 50; version++ {
		policy, err := cache.Get("org-a", "pol-1", version, false, func() ([]byte, error) { return []byte(allowAppDeploy), nil })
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
				policy, err := cache.Get("org-a", "pol-1", version, false, func() ([]byte, error) { return []byte(allowAppDeploy), nil })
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

func TestTwoOrgsWithTheSamePolicyIdEachGetTheirOwnForm(t *testing.T) {
	cache := NewCache(8)
	get := func(org, document string, deny bool) *Policy {
		policy, err := cache.Get(org, "pol-1", 1, deny, func() ([]byte, error) { return []byte(document), nil })
		if err != nil {
			t.Fatalf("%s: %v", org, err)
		}
		return policy
	}
	orgA, orgB := get("org-a", allowAppDeploy, false), get("org-b", denyAllApp, true)
	if orgA == orgB || cache.Len() != 2 {
		t.Fatalf("org B was given org A's form: %p %p len %d", orgA, orgB, cache.Len())
	}
	if !allowed(wide(orgA), "app:Deploy", "project/prj-a/app/x") || allowed(wide(orgB), "app:Deploy", "project/prj-a/app/x") {
		t.Error("an org was decided with the other org's statements")
	}
	if again := get("org-b", allowEverything, true); again != orgB {
		t.Error("org B's second lookup did not reuse its own form")
	}
}

func TestCacheRefusesAnOrgThatIsMissingOrMalformed(t *testing.T) {
	cache := NewCache(2)
	good := func() ([]byte, error) { return []byte(allowAppDeploy), nil }
	for _, org := range []string{"", "org/a", "..", "org a"} {
		if _, err := cache.Get(org, "pol-1", 1, false, good); err == nil {
			t.Errorf("org %q accepted", org)
		}
	}
}

func TestCacheRefusesAFormWhoseDenyBearingDiffersFromTheStoredFlag(t *testing.T) {
	cache := NewCache(4)
	plain := func() ([]byte, error) { return []byte(allowAppDeploy), nil }
	denying := func() ([]byte, error) { return []byte(denyAllApp), nil }
	if _, err := cache.Get("org-a", "pol-1", 1, true, plain); err == nil {
		t.Error("a form without a deny was accepted for a deny-bearing policy")
	}
	if _, err := cache.Get("org-a", "pol-2", 1, false, denying); err == nil {
		t.Error("a form with a deny was accepted for a policy created without one")
	}
	if cache.Len() != 0 {
		t.Error("a refused form was cached")
	}
	if _, err := cache.Get("org-a", "pol-3", 1, false, plain); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Get("org-a", "pol-3", 1, true, plain); err == nil {
		t.Error("a cache hit skipped the deny-bearing check")
	}
}
