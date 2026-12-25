package testgroups

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const module = "example.com/m"

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files["go.mod"] = "module " + module + "\n"
	for name, body := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const tagged = "//go:build integration\n\n"

func listed(t *testing.T, files map[string]string) []string {
	t.Helper()
	tests, err := Classify(tree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, test := range tests {
		lines = append(lines, strings.Join([]string{string(test.Group), test.Dir, test.Name}, " "))
	}
	return lines
}

func expect(t *testing.T, files map[string]string, want ...string) {
	t.Helper()
	got := listed(t, files)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

func TestAnUntaggedTestThatStartsNothingIsAUnitTest(t *testing.T) {
	expect(t, map[string]string{
		"internal/a/a_test.go": "package a\nfunc TestPure(t *testing.T) { _ = \"postgres:16\" }\nfunc TestMain(m *testing.M) {}\nfunc ExampleX() {}\n",
	}, "unit ./internal/a ExampleX", "unit ./internal/a TestPure")
}

func TestATaggedTestIsAnIntegrationTest(t *testing.T) {
	expect(t, map[string]string{
		"internal/a/a_test.go": tagged + `package a
import tc "github.com/testcontainers/testcontainers-go"
	func TestUnknown(t *testing.T) {}
	func TestNats(t *testing.T) { _, _ = tc.Run(nil, "nats:2.10-alpine") }
	func TestNoImage(t *testing.T) { _, _ = tc.Run(nil, image()) }
	func image() string { return "" }
`,
	}, "integration ./internal/a TestUnknown", "integration ./internal/a TestNats", "integration ./internal/a TestNoImage")
}

func TestAHelperInAnotherTestPackageDecidesTheGroup(t *testing.T) {
	expect(t, map[string]string{
		"internal/testutil/pg/pg.go": tagged + `package pg
import pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"
	func New() { _, _ = pgmod.Run(nil, "x") }
`,
		"internal/testutil/bus/bus.go": `package bus
import tc "github.com/testcontainers/testcontainers-go"
import "` + module + `/internal/testutil/testimages"
	func New() { _, _ = tc.GenericContainer(nil, request(testimages.NATS210Alpine)) }
`,
		"internal/a/a_test.go": tagged + `package a
import "` + module + `/internal/testutil/pg"
import "` + module + `/internal/testutil/bus"
	func TestStore(t *testing.T) { pg.New() }
	func TestBus(t *testing.T) { bus.New() }
`,
	}, "integration ./internal/a TestStore", "integration ./internal/a TestBus")
}

func TestAnUntaggedTestThatStartsAContainerLeavesTheUnitGroup(t *testing.T) {
	expect(t, map[string]string{
		"internal/a/a_test.go": `package a
import "os/exec"
	func TestCli(t *testing.T) { run() }
	func run() { _ = exec.Command("docker", "run", "alpine:3.20") }
	func TestPure(t *testing.T) {}
`,
		"internal/b/b_test.go": `package b
import "github.com/docker/docker/client"
	func TestDaemon(t *testing.T) { _, _ = client.NewClientWithOpts(client.FromEnv) }
	func TestStub(t *testing.T) { _, _ = client.NewClientWithOpts(client.WithHost("tcp://x")) }
`,
	}, "integration ./internal/a TestCli", "unit ./internal/a TestPure", "integration ./internal/b TestDaemon", "unit ./internal/b TestStub")
}

func TestATaggedTestMainCountsForEveryTaggedTest(t *testing.T) {
	expect(t, map[string]string{
		"internal/a/main_test.go": tagged + `package a
import pgmod "github.com/testcontainers/testcontainers-go/modules/postgres"
	func TestMain(m *testing.M) { _, _ = pgmod.Run(nil, "x") }
`,
		"internal/a/a_test.go": "package a\nfunc TestPure(t *testing.T) {}\n",
		"internal/a/b_test.go": tagged + "package a\nimport tc \"github.com/testcontainers/testcontainers-go\"\nfunc TestRedis(t *testing.T) { _, _ = tc.Run(nil, \"redis:7\") }\n",
	}, "unit ./internal/a TestPure", "integration ./internal/a TestRedis")
}

func TestATestNoCIBuildSeesIsReportedWithItsBuildLine(t *testing.T) {
	tests, err := Classify(tree(t, map[string]string{
		"pkg/a/live_test.go": "//go:build live\n\npackage a\nfunc TestLive(t *testing.T) {}\n",
		"cmd/b/b_test.go":    tagged + "package main\nfunc TestCmd(t *testing.T) {}\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(tests) != 2 || tests[0].Group != Integration || tests[1].Group != NotRun || tests[1].BuildLine != "//go:build live" {
		t.Fatalf("%+v", tests)
	}
}

func TestAFileThatDoesNotParseIsAnError(t *testing.T) {
	if _, err := Classify(tree(t, map[string]string{"internal/a/a_test.go": "not go"})); err == nil {
		t.Fatal("accepted")
	}
}

// Integration tests run with -tags=integration only: one that this build leaves out would never run.
func TestATestThatStartsAContainerAndIsLeftOutOfTheIntegrationBuildIsAnError(t *testing.T) {
	_, err := Classify(tree(t, map[string]string{
		"internal/a/a_test.go": "//go:build !integration\n\npackage a\nimport \"os/exec\"\n\tfunc TestCli(t *testing.T) { _ = exec.Command(\"docker\", \"ps\") }\n",
	}))
	if err == nil || !strings.Contains(err.Error(), "./internal/a TestCli") {
		t.Fatalf("got %v", err)
	}
}
