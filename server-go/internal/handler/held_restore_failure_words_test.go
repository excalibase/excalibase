package handler

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// The owner of a restore that failed reads why and what to do, not only that something failed.
func TestTheOwnerReadsWhyAKeptBackupWasNotRestored(t *testing.T) {
	for _, reason := range service.HeldRestoreReasons() {
		if got := publicFailureMessage(reason); got != reason {
			t.Errorf("the customer reads %q instead of %q", got, reason)
		}
		if reason != service.HeldRestoreInterruptedReasonBefore && !strings.Contains(strings.ToLower(reason), "download it") {
			t.Errorf("%q does not say what to do next", reason)
		}
		if got := publicFailureMessage(reason + " pod x-0 failed"); got != "" {
			t.Errorf("more than our own sentence is shown: %q", got)
		}
	}
}

// The list names each sentence by its constant: a copy of the words would hide a reason again once the words change.
func TestTheSentencesACustomerReadsAreNamedNotCopied(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "failure_view.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	ast.Inspect(file, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || spec.Names[0].Name != "customerSafeFailures" {
			return true
		}
		for _, sentence := range spec.Values[0].(*ast.CompositeLit).Elts {
			seen++
			if text, copied := sentence.(*ast.BasicLit); copied {
				t.Errorf("copied words: %s", text.Value)
			}
		}
		return false
	})
	if seen < 10 {
		t.Errorf("found %d sentences: this test no longer sees the list", seen)
	}
}
