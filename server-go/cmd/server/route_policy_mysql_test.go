package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// mysqlRefusal opens every refusal; a row with a reason appends it (EXC-619).
const mysqlRefusal = `"not available for MySQL projects`

// ADR 0041, EXC-583: a database route answers a MySQL project only when its
// row says it serves MySQL; every other one is refused with 409 before a
// handler can run Postgres against it. Walking the table is what catches a
// route added later without saying whether it serves MySQL.
func TestDatabaseRoutesRefuseAMySQLProjectUnlessTheyServeIt(t *testing.T) {
	harness, principals := policyRouterWith(t, func(inst *domain.DatabaseInstance) { inst.DBType = domain.MySQL })
	owner := principalNamed(t, principals, "orgOwner")
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatalf("route policy table: %v", err)
	}
	served := 0
	for key, row := range index {
		if !row.Database || row.Param != routepolicy.ParamProject || row.Owner != routepolicy.OwnerProjectAccess {
			continue
		}
		t.Run(key.String(), func(t *testing.T) {
			code, body := harness.request(key.Method, concreteRequestPath(key.Pattern), owner.token)
			if problem := mysqlAnswerProblem(row, code, body); problem != "" {
				t.Fatal(problem)
			}
		})
		if row.MySQL {
			served++
		}
	}
	if served == 0 {
		t.Error("no database route serves MySQL: pause, resume, upgrade and the plan change must")
	}
}

// What MySQL projects are served: their lifecycle (EXC-583), their
// logins (EXC-584), their backups (EXC-586) and their logs and metrics
// (EXC-653). WAL lag and the platform backup schedule stay Postgres's.
func TestMySQLLifecycleRoutesServeMySQL(t *testing.T) {
	index, err := routepolicy.Index()
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []routepolicy.Key{
		{Method: "POST", Pattern: "/api/provision/{projectId}/pause"},
		{Method: "POST", Pattern: "/api/provision/{projectId}/resume"},
		{Method: "POST", Pattern: "/api/provision/{projectId}/upgrade"},
		{Method: "POST", Pattern: "/api/provision/{projectId}/tier"},
		// EXC-953: a MySQL database grows from one copy to three on MOCO.
		{Method: "PUT", Pattern: "/api/provision/{projectId}/copies"},
		// EXC-1244: the disk warning tells the customer to grow it.
		{Method: "POST", Pattern: "/api/provision/{projectId}/storage"},
		// EXC-1012: the MCP copies tool and the Studio notice read the database first.
		{Method: "GET", Pattern: "/api/provision/{projectId}/cluster"},
		{Method: "GET", Pattern: "/api/provision/{projectId}/credentials"},
		{Method: "POST", Pattern: "/api/provision/{projectId}/credentials/rotate"},
		{Method: "GET", Pattern: "/api/projects/{projectId}/db-endpoint/"},
		{Method: "PUT", Pattern: "/api/projects/{projectId}/db-endpoint/"},
		{Method: "POST", Pattern: "/api/provision/{projectId}/backup/trigger"},
		{Method: "GET", Pattern: "/api/provision/{projectId}/backup/list"},
		{Method: "POST", Pattern: "/api/provision/{projectId}/backup/restore"},
		{Method: "GET", Pattern: "/api/provision/{projectId}/backup/restore/{jobId}"},
		// EXC-653: logs search and CPU/memory, as on Postgres.
		{Method: "GET", Pattern: "/api/provision/{projectId}/logs"},
		{Method: "GET", Pattern: "/api/provision/{projectId}/metrics/current"},
		{Method: "GET", Pattern: "/api/provision/{projectId}/metrics/history"},
	} {
		if row, ok := index[key]; !ok || !row.MySQL {
			t.Errorf("%s does not serve MySQL projects", key)
		}
	}
}

// mysqlAnswerProblem is what is wrong with a route's answer to a MySQL
// project, or "".
func mysqlAnswerProblem(row routepolicy.Row, code int, body string) string {
	refused := code == 409 && strings.Contains(body, mysqlRefusal)
	switch {
	case row.MySQL && refused:
		return fmt.Sprintf("a route the table says serves MySQL refused it: %d %s", code, strings.TrimSpace(body))
	case !row.MySQL && !refused:
		return fmt.Sprintf("a Postgres-only route answered %d (%s); want 409 %s", code, strings.TrimSpace(body), mysqlRefusal)
	case row.MySQLRefusal != "" && !strings.Contains(body, row.MySQLRefusal[:20]):
		return "the refusal does not say why: " + strings.TrimSpace(body)
	}
	return ""
}
