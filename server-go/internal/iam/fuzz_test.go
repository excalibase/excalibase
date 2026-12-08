package iam

import (
	"reflect"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

func FuzzPolicyDocument(f *testing.F) {
	for _, seed := range []string{
		allowAppDeploy, denyAllApp, allowEverything, ``, `{}`, `null`, `[]`, `{"version":1,"statements":[]}`,
		`{"version":1,"statements":[{"effect":"allow","actions":["app:*","site:Get"],"resources":["project/p/*","org"]}]}`,
		`{"Version":1,"statements":[]}`, `{"version":1,"version":1,"statements":[]}`, `{"version":1.0,"statements":[]}`,
		`{"version":1,"statements":[{"effect":"allow","actions":["platform:*"],"resources":["*"]}]}`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		doc, err := ParseDocument(raw)
		if err != nil {
			return
		}
		again := reparse(t, doc)
		if !reflect.DeepEqual(doc, again) {
			t.Fatalf("re-encoding changed the document: %+v vs %+v", doc, again)
		}
		requireSameDecisions(t, doc, again)
	})
}

func reparse(t *testing.T, doc Document) Document {
	t.Helper()
	encoded, err := doc.Encode()
	if err != nil {
		t.Fatalf("accepted document does not encode: %v", err)
	}
	again, err := ParseDocument(encoded)
	if err != nil {
		t.Fatalf("encoding %s of an accepted document is refused: %v", encoded, err)
	}
	return again
}

func requireSameDecisions(t *testing.T, one, two Document) {
	t.Helper()
	first, err := Compile("pol-1", 1, one)
	if err != nil {
		t.Fatalf("an accepted document does not compile: %v", err)
	}
	second, err := Compile("pol-1", 1, two)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range authz.All() {
		for _, resource := range probesFor(one) {
			if Decide(wide(first), action, resource) != Decide(wide(second), action, resource) {
				t.Fatalf("%s on %s decides differently after re-encoding", action, resource)
			}
		}
	}
}

// probesFor are resources a document's own patterns reach, plus ones they miss.
func probesFor(doc Document) []string {
	probes := []string{"org", "project/prj-a", "project/prj-ab/app/x"}
	for _, statement := range doc.Statements {
		for _, pattern := range statement.Resources {
			base := strings.TrimSuffix(pattern, "/*")
			if base == "*" {
				continue
			}
			probes = append(probes, base, base+"/x", base+"x")
		}
	}
	return probes
}
