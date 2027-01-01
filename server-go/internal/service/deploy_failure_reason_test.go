package service

import (
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// A failed deploy's reason is read by the customer in Studio and through MCP (EXC-1070).
func TestADeployFailureForCapacityNamesNeitherNodesNorFigures(t *testing.T) {
	const detail = "node-b has 0 of 110 pod slots free, node-c is tainted"
	err := withDetail(ErrAppCapacity, "%s", detail)
	got := deployFailureReason("dep-1", err, "org1-p1")
	if got != ErrAppCapacity.Error() {
		t.Fatalf("got %q, want the sentinel's own words", got)
	}
	testutil.AssertNoPlatformWords(t, got)
	if !strings.Contains(detail, "node-") || strings.Contains(got, "node-") || strings.ContainsAny(got, "0123456789") {
		t.Fatalf("node or figure in %q", got)
	}
}

func TestARolloutFailureIsOneOfOurSentencesByItsKind(t *testing.T) {
	cases := map[string]string{
		`container "web" was OOMKilled (exit 137) on node node-c`:                                deployFailureSentences["out_of_memory"],
		`pod web-7d9f in namespace org1-p1: ImagePullBackOff pulling registry.internal:5000/web`: deployFailureSentences["image"],
		`pod web-7d9f is in CrashLoopBackOff on node-b`:                                          deployFailureSentences["crashing"],
		`0/3 nodes are available: 3 Insufficient cpu`:                                            deployFailureSentences["no_capacity"],
	}
	for raw, want := range cases {
		got := deployFailureReason("dep-1", fmt.Errorf("%w: %s", k8s.ErrAppRollout, raw), "org1-p1")
		if got != want {
			t.Errorf("%q read as %q, want %q", raw, got, want)
		}
		testutil.AssertNoPlatformWords(t, got)
	}
}

func TestAnUnknownRolloutFailureIsAPlainSentenceWithAReference(t *testing.T) {
	err := fmt.Errorf("%w: webhook admission.test.svc denied the request on node node-b", k8s.ErrAppRollout)
	got := deployFailureReason("dep-1", err)
	if !strings.HasPrefix(got, "Your app did not start.") || !strings.Contains(got, "(ref "+deployRef("dep-1")+")") {
		t.Fatalf("got %q", got)
	}
	if !strings.Contains(err.Error(), "node-") || strings.Contains(got, "node-") || strings.Contains(got, "webhook") {
		t.Fatalf("the cluster's words reached the customer: %q", got)
	}
	if deployRef("dep-1") == deployRef("dep-2") {
		t.Fatal("two deploys share a reference")
	}
}

// The control: what the app's own deploy said, or our own refusal, keeps its words, with the cluster's names scrubbed.
func TestWhatTheAppsOwnDeployStepSaidKeepsItsWords(t *testing.T) {
	got := deployFailureReason("dep-1", said("the pre-deploy command exited 3: migrate failed in org1-p1"), "org1-p1")
	if got != "the pre-deploy command exited 3: migrate failed in the project" {
		t.Fatalf("got %q", got)
	}
}
