package testgroups

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// notInCI is the build line of a test that needs a live cluster or k3d, which no CI job runs.
var notInCI = regexp.MustCompile(`^//go:build .*(live|live3node|livesessions|k3d)\b`)

func TestThePlanNamesTestsOnlyWhereAPackageHoldsBothGroups(t *testing.T) {
	tests := []Test{
		{Dir: "./a", Name: "TestA", Group: Unit, Plain: true, Tagged: true},
		{Dir: "./a", Name: "TestLongerName", Group: Unit, Plain: true, Tagged: true},
		{Dir: "./a", Name: "TestDB", Group: Integration, Tagged: true},
		{Dir: "./b", Name: "TestB", Group: Unit, Plain: true, Tagged: true},
		{Dir: "./c", Name: "TestDocker", Group: Integration, Plain: true, Tagged: true},
		{Dir: "./c", Name: "TestC", Group: Unit, Plain: true, Tagged: true},
		{Dir: "./d", Name: "TestLive", Group: NotRun},
	}
	for group, want := range map[Group][]Run{
		Unit:        {{"./a", "", "", 2}, {"./b", "", "", 1}, {"./c", "-run", "^(TestC)$", 1}},
		Integration: {{"./a", "-run", "^(TestDB)$", 1}, {"./c", "-skip", "^(TestC)$", 1}},
	} {
		got, err := Plan(tests, group)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("%s: got %+v", group, got)
		}
		for index := range want {
			if got[index] != want[index] {
				t.Errorf("%s: got %+v, want %+v", group, got[index], want[index])
			}
		}
	}
}

func TestAPatternTooLongForOneArgumentIsAnError(t *testing.T) {
	long := "Test" + strings.Repeat("x", maxPattern)
	_, err := Plan([]Test{{Dir: "./a", Name: long, Group: Integration, Tagged: true}, {Dir: "./a", Name: long + "y", Group: Unit, Plain: true, Tagged: true}}, Integration)
	if err == nil || !strings.Contains(err.Error(), "./a") {
		t.Fatalf("got %v", err)
	}
}

// Every test of the repository runs in exactly one of the two jobs, or needs a live cluster.
func TestEveryTestOfTheRepositoryRunsOnce(t *testing.T) {
	tests, err := Classify("../..")
	if err != nil {
		t.Fatal(err)
	}
	ran := map[[2]string]int{}
	for _, group := range []Group{Unit, Integration} {
		countRuns(t, tests, group, ran)
	}
	for _, test := range tests {
		times := ran[[2]string{test.Dir, test.Name}]
		switch {
		case test.Group == NotRun && !notInCI.MatchString(test.BuildLine):
			t.Errorf("%s %s is in no CI build (%q) and is not a live or k3d test", test.Dir, test.Name, test.BuildLine)
		case test.Group != NotRun && times != 1:
			t.Errorf("%s %s runs %d times", test.Dir, test.Name, times)
		}
	}
	if len(ran) < 20_000 {
		t.Errorf("only %d tests found", len(ran))
	}
}

// countRuns adds to ran every test that the go test calls of the group would run.
func countRuns(t *testing.T, tests []Test, group Group, ran map[[2]string]int) {
	t.Helper()
	runs, err := Plan(tests, group)
	if err != nil {
		t.Fatal(err)
	}
	byDir := map[string][]Test{}
	for _, test := range tests {
		if group == Unit && test.Plain || group == Integration && test.Tagged {
			byDir[test.Dir] = append(byDir[test.Dir], test)
		}
	}
	for _, run := range runs {
		names := regexp.MustCompile(run.Pattern)
		for _, test := range byDir[run.Dir] {
			if run.Flag == "" || names.MatchString(test.Name) == (run.Flag == "-run") {
				ran[[2]string{test.Dir, test.Name}]++
			}
		}
	}
}

// Both groups have a job, and the coverage of both is merged.
func TestCIRunsBothGroups(t *testing.T) {
	workflow, err := os.ReadFile("../../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{
		"run: scripts/test-group.sh unit",
		"run: scripts/test-group.sh integration",
		"path: server-go/coverage-unit.out",
		"path: server-go/coverage-integration.out",
		"run: scripts/merge-coverprofiles.sh coverage.out coverage-unit.out coverage-integration.out",
	} {
		if strings.Count(string(workflow), line+"\n") != 1 {
			t.Errorf("ci.yml does not hold %q exactly once", line)
		}
	}
}
