package mcpserver

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// docs/iam.md is the reference for access policies. These tests hold it to the code: every action, route,
// tool, limit and example in it is read back from the page and checked against the registry, the route table
// and the policy engine, so the page cannot say something the code does not.

const (
	iamDocPath    = "../../../docs/iam.md"
	goldenPath    = "../routepolicy/testdata/actions.golden"
	checkPolicy   = "<!-- check:policy -->"
	checkCreation = "<!-- check:create-policy -->"
)

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(raw)
}

// section is the text from a heading to the next heading of the same or a higher level.
func section(t *testing.T, doc, heading string) string {
	t.Helper()
	level := len(heading) - len(strings.TrimLeft(heading, "#"))
	_, rest, found := strings.Cut(doc, "\n"+heading+"\n")
	if !found {
		t.Fatalf("docs/iam.md has no heading %q", heading)
	}
	next := regexp.MustCompile(`(?m)^#{1,` + fmt.Sprint(level) + `} `).FindStringIndex(rest)
	if next == nil {
		return rest
	}
	return rest[:next[0]]
}

// tableRows are the cells of every body row of the markdown tables in text, with backticks removed.
func tableRows(text string) [][]string {
	var rows [][]string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "| ") || strings.HasPrefix(line, "|---") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "| "), " | ")
		for i := range cells {
			cells[i] = strings.ReplaceAll(strings.TrimSpace(cells[i]), "`", "")
		}
		rows = append(rows, cells)
	}
	return rows
}

// goldenRoutes is every route of the table as "METHOD path" with its action.
func goldenRoutes(t *testing.T) map[string]string {
	t.Helper()
	routes := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(readText(t, goldenPath)), "\n") {
		cells := strings.Split(line, "\t")
		routes[cells[0]+" "+cells[1]] = cells[2]
	}
	return routes
}

// fencedAfter returns the body of the ```json block that follows each marker.
func fencedAfter(doc, marker string) []string {
	var blocks []string
	for _, part := range strings.Split(doc, marker+"\n")[1:] {
		body := strings.TrimPrefix(part, "```json\n")
		blocks = append(blocks, body[:strings.Index(body, "```")])
	}
	return blocks
}

func TestDocPoliciesParse(t *testing.T) {
	doc := readText(t, iamDocPath)
	policies := fencedAfter(doc, checkPolicy)
	if len(policies) != 3 {
		t.Fatalf("expected 3 marked policy examples, found %d", len(policies))
	}
	for i, block := range policies {
		if _, err := iam.ParseDocument([]byte(block)); err != nil {
			t.Errorf("policy example %d: %v", i, err)
		}
	}
	creations := fencedAfter(doc, checkCreation)
	if len(creations) != 1 {
		t.Fatalf("expected 1 create-policy example, found %d", len(creations))
	}
	var body struct {
		Name     string          `json:"name"`
		Document json.RawMessage `json:"document"`
	}
	if err := json.Unmarshal([]byte(creations[0]), &body); err != nil || body.Name == "" {
		t.Fatalf("create-policy example: %v", err)
	}
	if _, err := iam.ParseDocument(body.Document); err != nil {
		t.Errorf("create-policy example document: %v", err)
	}
}

// answer decides one action on one resource under one example policy held org-wide.
func answer(t *testing.T, block string, action authz.Action, resource string) bool {
	t.Helper()
	doc, err := iam.ParseDocument([]byte(block))
	if err != nil {
		t.Fatal(err)
	}
	policy, err := iam.Compile("doc-example", 1, doc)
	if err != nil {
		t.Fatal(err)
	}
	return iam.Decide([]iam.Grant{{Policy: policy, Scope: iam.ScopeAll}}, action, resource).Allowed
}

func TestDocExamplesSayWhatTheyClaim(t *testing.T) {
	examples := fencedAfter(readText(t, iamDocPath), checkPolicy)
	const app = "project/prj-abc123/database/proj-key0000001/app/"
	checks := []struct {
		name     string
		example  int
		action   authz.Action
		resource string
		want     bool
	}{
		{"deploy the named app", 0, authz.AppDeploy, app + "web", true},
		{"not another app", 0, authz.AppDeploy, app + "api", false},
		{"not another action", 0, authz.AppDelete, app + "web", false},
		{"deny beats the allow", 1, authz.DatabaseGetCredentials, "project/prj-abc123/database/proj-key0000001", false},
		{"allow reaches the rest", 1, authz.AppDeploy, app + "web", true},
		{"the project itself", 2, authz.ProjectGet, "project/prj-abc123", true},
		{"slash star never matches the project", 2, authz.AppGet, "project/prj-abc123", false},
		{"slash star matches under it", 2, authz.AppDeploy, app + "web", true},
		{"a sibling project is not matched", 2, authz.AppGet, "project/prj-abc1234/database/k/app/web", false},
	}
	for _, c := range checks {
		if got := answer(t, examples[c.example], c.action, c.resource); got != c.want {
			t.Errorf("%s: %s on %s allowed=%v, want %v", c.name, c.action, c.resource, got, c.want)
		}
	}
}

var actionInText = regexp.MustCompile("`([a-z]+):([A-Z][A-Za-z]*|\\*)`")

func TestEveryActionNamedInTheDocExists(t *testing.T) {
	known := map[string]bool{}
	services := map[string]bool{}
	for _, action := range authz.All() {
		known[string(action)] = true
		services[action.Service()] = true
	}
	for _, match := range actionInText.FindAllStringSubmatch(readText(t, iamDocPath), -1) {
		name := match[1] + ":" + match[2]
		if match[2] == "*" && services[match[1]] || known[name] {
			continue
		}
		t.Errorf("docs/iam.md names %s, which is not an action", name)
	}
}

func TestActionTablesEqualTheRegistry(t *testing.T) {
	names := map[string]string{"viewer": "ViewerAccess", "developer": "DeveloperAccess", "admin": "AdminAccess", "owner": "OwnerAccess"}
	want := map[string]string{}
	for _, action := range authz.All() {
		if action.Service() == authz.ServicePlatform {
			continue
		}
		role, held := routepolicy.RoleFor(action)
		want[string(action)] = map[bool]string{true: names[role], false: "none"}[held]
	}
	got := map[string]string{}
	actions := section(t, readText(t, iamDocPath), "## Actions")
	for _, part := range strings.Split(actions, "\n### ")[1:] {
		service, body, _ := strings.Cut(part, "\n")
		for _, row := range tableRows(body) {
			if len(row) != 2 || row[0] == "Lowest policy" {
				continue
			}
			for _, verb := range strings.Split(row[1], ", ") {
				got[strings.TrimSpace(service)+":"+verb] = row[0]
			}
		}
	}
	for action, policy := range want {
		if got[action] != policy {
			t.Errorf("%s: docs say %q, the registry says %q", action, got[action], policy)
		}
	}
	for action := range got {
		if _, found := want[action]; !found {
			t.Errorf("docs list %s, which is not an action", action)
		}
	}
}

func TestOwnerAccessRowNamesTheOwnerOnlyActions(t *testing.T) {
	var owner []string
	for _, action := range authz.All() {
		if role, held := routepolicy.RoleFor(action); held && role == "owner" {
			owner = append(owner, string(action))
		}
	}
	sort.Strings(owner)
	row := ""
	for _, cells := range tableRows(section(t, readText(t, iamDocPath), "## Built-in policies")) {
		if cells[0] == "OwnerAccess" {
			row = cells[2]
		}
	}
	for _, action := range owner {
		if !strings.Contains(row, action) {
			t.Errorf("the OwnerAccess row does not name %s", action)
		}
	}
	if len(owner) != 3 || strings.Count(row, ":") != len(owner) {
		t.Errorf("owner-only actions are %v; the row says %q", owner, row)
	}
	prose := strings.Replace(readText(t, iamDocPath), section(t, readText(t, iamDocPath), "## Actions"), "", 1)
	for _, name := range regexp.MustCompile("`(\\w+Access)`").FindAllStringSubmatch(prose, -1) {
		if !iam.IsManagedID(name[1]) {
			t.Errorf("%s is not a built-in policy", name[1])
		}
	}
}

func TestDocLimitsEqualTheCode(t *testing.T) {
	doc := readText(t, iamDocPath)
	limits := map[string]int{
		"Statements per policy":                             iam.MaxStatements,
		"Resources per statement":                           iam.MaxResourcesPerStatement,
		"Resources per policy":                              iam.MaxResourcesPerDocument,
		"Size of a policy document":                         iam.MaxDocumentBytes / 1024,
		"Custom policies per org":                           storage.MaxPoliciesPerOrg,
		"Attachments held by one person or service account": storage.MaxAttachmentsPerPerson,
	}
	found := 0
	for _, row := range tableRows(section(t, doc, "### Limits")) {
		want, known := limits[row[0]]
		if !known {
			continue
		}
		found++
		if !strings.HasPrefix(row[1], fmt.Sprint(want)) {
			t.Errorf("%s: docs say %q, the code says %d", row[0], row[1], want)
		}
	}
	if found != len(limits) {
		t.Errorf("the limits table holds %d of the %d limits checked", found, len(limits))
	}
	for _, sentence := range []string{
		fmt.Sprintf("at most %d active keys", storage.MaxActiveKeysPerServiceAccount),
		fmt.Sprintf("holds at most %d service accounts", storage.MaxServiceAccountsPerOrg),
		fmt.Sprintf("`expiresInDays` is 1 to %d", int(storage.MaxServiceAccountKeyLifetime.Hours()/24)),
		fmt.Sprintf("`expiresInSeconds` (%d)", int(confirmTTL.Seconds())),
	} {
		if !strings.Contains(doc, sentence) {
			t.Errorf("docs/iam.md does not say %q", sentence)
		}
	}
}

func TestDocRouteTablesEqualTheRouteTable(t *testing.T) {
	doc := readText(t, iamDocPath)
	golden := goldenRoutes(t)
	listed := map[string]bool{}
	for _, row := range tableRows(section(t, doc, "## API routes")) {
		if row[0] == "Method" {
			continue
		}
		key := row[0] + " " + row[1]
		listed[key] = true
		if golden[key] != row[2] {
			t.Errorf("%s: docs say %s, the route table says %q", key, row[2], golden[key])
		}
	}
	for key := range golden {
		if strings.Contains(key, "/api/orgs/{orgId}/iam/") && !listed[key] {
			t.Errorf("the route table has %s and the docs do not", key)
		}
	}
}

func TestDocServiceAccountRoutesEqualTheMarkedRows(t *testing.T) {
	golden := goldenRoutes(t)
	marked := map[string]bool{}
	for _, key := range routepolicy.ServiceAccountRoutes() {
		marked[key.Method+" "+key.Pattern] = true
	}
	listed := map[string]bool{}
	for _, row := range tableRows(section(t, readText(t, iamDocPath), "### What a service account key may call")) {
		if row[0] == "Method" {
			continue
		}
		key := row[0] + " " + row[1]
		listed[key] = true
		if !marked[key] || golden[key] != row[2] {
			t.Errorf("%s: marked for service accounts=%v, route table action %q, docs say %s", key, marked[key], golden[key], row[2])
		}
	}
	for key := range marked {
		if strings.HasPrefix(key, "POST ") && !listed[key] {
			t.Errorf("a service account may call %s and the docs do not list it", key)
		}
	}
}

func TestDocToolTableEqualsTheIAMTools(t *testing.T) {
	golden := goldenRoutes(t)
	tools := map[string]entry{}
	for _, tool := range catalogue() {
		if tool.feature == features.IAM {
			tools[tool.name] = tool
		}
	}
	listed := map[string]bool{}
	for _, row := range tableRows(section(t, readText(t, iamDocPath), "## MCP tools")) {
		if row[0] == "Tool" || len(row) != 4 {
			continue
		}
		listed[row[0]] = true
		tool, known := tools[row[0]]
		if !known {
			t.Errorf("docs list the tool %s, which is not offered with FEATURE_IAM", row[0])
			continue
		}
		if golden[row[1]] != row[2] {
			t.Errorf("%s: route %s has action %q in the route table, docs say %s", row[0], row[1], golden[row[1]], row[2])
		}
		if asks := tool.access == writeTool; asks != (row[3] == "yes") {
			t.Errorf("%s: docs say asks first=%s, the tool's access is %v", row[0], row[3], tool.access)
		}
	}
	for name := range tools {
		if !listed[name] {
			t.Errorf("the tool %s is offered with FEATURE_IAM and the docs do not list it", name)
		}
	}
	if !strings.Contains(readText(t, iamDocPath), fmt.Sprintf("has %d tools for policies", len(tools))) {
		t.Errorf("docs/iam.md does not say there are %d tools", len(tools))
	}
}
