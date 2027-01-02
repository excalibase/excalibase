package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// kindProof names, for a kind of work on the queue, the tests that hold what the queue cannot see by itself.
type kindProof struct {
	gate     string // refused, or meant to go on (Route.GoesOn), while our database is older or nobody can tell
	lease    string // beside a click and a pass of today's way, and on two servers at once
	takeBack string // taken back before, during and after each step
}

// kindProofs has one line for every kind in queueRoutes.
var kindProofs = map[string]kindProof{}

// kindOwes names the tests one kind has to bring besides.
var kindOwes = map[string][]string{
	// A restore that is told "not yet" asks again: it never goes on without the customer's last writes (shipLastWAL).
	storage.RestoreRoute: {"TestARestoreWaitsForTheLastWrites"},
}

// By themselves the queue's own tests stay green for a new kind.
func TestEveryKindOnTheQueueBringsItsProofs(t *testing.T) {
	tests := testFiles(t, ".", "../../internal/service", "../../internal/duework", "../../internal/storage/postgres")
	for kind := range queueRoutes() {
		for _, what := range missingProofs(kindProofs[kind], tests, kindOwes[kind]...) {
			t.Errorf("the kind %q has no test for %s: write it and name it in kindProofs", kind, what)
		}
	}
	// the guard itself, on kinds that are not there
	here := "TestEveryKindOnTheQueueBringsItsProofs"
	nobodys := "TestNobodyWrote" + "This"
	for _, c := range []struct {
		proof kindProof
		owes  []string
		want  []string
	}{
		{kindProof{}, nil, []string{"the gate", "the lease", "the take-back"}},
		{kindProof{gate: here, lease: here, takeBack: nobodys}, nil, []string{"the take-back"}},
		{kindProof{gate: here, lease: here, takeBack: here}, []string{here, nobodys}, []string{nobodys}},
		{kindProof{gate: here, lease: here, takeBack: here}, []string{here}, nil},
	} {
		if got := missingProofs(c.proof, tests, c.owes...); !slices.Equal(got, c.want) {
			t.Errorf("%+v: missing %v, want %v", c.proof, got, c.want)
		}
	}
}

func missingProofs(proof kindProof, tests string, owes ...string) (missing []string) {
	wanted := [][2]string{{"the gate", proof.gate}, {"the lease", proof.lease}, {"the take-back", proof.takeBack}}
	for _, name := range owes {
		wanted = append(wanted, [2]string{name, name})
	}
	for _, p := range wanted {
		if p[1] == "" || !regexp.MustCompile(`(?m)^func `+regexp.QuoteMeta(p[1])+`\(`).MatchString(tests) {
			missing = append(missing, p[0])
		}
	}
	return missing
}

func testFiles(t *testing.T, folders ...string) string {
	t.Helper()
	var texts strings.Builder
	for _, folder := range folders {
		files, _ := filepath.Glob(filepath.Join(folder, "*_test.go"))
		if len(files) == 0 {
			t.Fatalf("no tests in %s", folder)
		}
		for _, file := range files {
			body, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			texts.Write(body)
			texts.WriteByte('\n')
		}
	}
	return texts.String()
}
