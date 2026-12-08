package iam

import (
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
)

// decideBudget is the plan's limit for one decision over ten attached policies.
const decideBudget = 50 * time.Microsecond

// tenGrants is the worst case for Decide: ten policies, none of whose
// statements stops the scan early, and a request none of them allows.
func tenGrants(tb testing.TB) []Grant {
	tb.Helper()
	statement := func(effect, action, resource string) string {
		return `{"effect":"` + effect + `","actions":["` + action + `"],"resources":["` + resource + `"]}`
	}
	grants := make([]Grant, 0, 10)
	for i := 0; i < 10; i++ {
		body := strings.Join([]string{
			statement("allow", "app:*", "project/prj-a/*"), statement("allow", "site:Get", "project/prj-b/*"),
			statement("allow", "database:GetInfo", "project/prj-a/database/*"), statement("deny", "function:Delete", "project/prj-a/*"),
		}, ",")
		grants = append(grants, Grant{Policy: mustPolicy(tb, "pol-"+string(rune('a'+i)), `{"version":1,"statements":[`+body+`]}`), Scope: ProjectScope("prj-a")})
	}
	return grants
}

func BenchmarkDecide(b *testing.B) {
	grants := tenGrants(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Decide(grants, authz.AppDeploy, "project/prj-a/app/x")
	}
}

// The time budget takes the fastest of several samples, so a busy CI machine
// can only make a sample slower than the code is. The allocation check is
// exact and does not depend on the machine at all. A race build is skipped for
// time because the detector multiplies every cost.
func TestDecideStaysWithinItsBudget(t *testing.T) {
	grants := tenGrants(t)
	run := func() { Decide(grants, authz.AppDeploy, "project/prj-a/app/x") }
	if allocations := testing.AllocsPerRun(200, run); allocations != 0 {
		t.Errorf("Decide allocates %.0f times per call, want 0", allocations)
	}
	if raceEnabled || testing.Short() {
		t.Skip("time budget is measured without -race and -short")
	}
	const calls, samples = 20000, 9
	best := time.Hour
	for sample := 0; sample < samples; sample++ {
		start := time.Now()
		for i := 0; i < calls; i++ {
			run()
		}
		if each := time.Since(start) / calls; each < best {
			best = each
		}
	}
	if best > decideBudget {
		t.Errorf("Decide takes %v with ten policies, budget %v", best, decideBudget)
	}
}
