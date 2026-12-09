package decision

import (
	"net/http"
	"sort"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

var (
	fuzzKeysOnce sync.Once
	fuzzKeys     []routepolicy.Key
	fuzzIndex    map[routepolicy.Key]routepolicy.Row
)

func fuzzRows(t testing.TB) ([]routepolicy.Key, map[routepolicy.Key]routepolicy.Row) {
	fuzzKeysOnce.Do(func() {
		index, err := routepolicy.Index()
		if err != nil {
			t.Fatal(err)
		}
		fuzzIndex = index
		for key := range index {
			fuzzKeys = append(fuzzKeys, key)
		}
		sort.Slice(fuzzKeys, func(i, j int) bool { return fuzzKeys[i].String() < fuzzKeys[j].String() })
	})
	return fuzzKeys, fuzzIndex
}

var fuzzMethods = []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions}

// fuzzCaller reads a credential out of the bits the fuzzer chose: who it is and every limit it may carry.
func fuzzCaller(bits uint16) Caller {
	flag := func(position uint) bool { return bits&(1<<position) != 0 }
	caller := Caller{UserID: "usr-1", Anonymous: flag(0), PlatformAdmin: flag(1), ReadOnly: flag(2), NonSession: flag(3),
		Restricted: flag(4), MetricsKey: flag(5), SiteDeployToken: flag(6)}
	if flag(7) {
		caller.Capabilities = []string{bootstrapCapa}
	}
	if flag(6) {
		caller.BoundSiteID = testSite
	}
	switch pick := (bits >> 8) & 3; {
	case pick == 2:
		caller.BoundProjectID, caller.BoundContainerID = otherProject, otherProject
	case pick == 1 || caller.MetricsKey || caller.SiteDeployToken:
		// A deploy token and a metrics key are always minted for one project; an unbound one is not a credential.
		caller.BoundProjectID, caller.BoundContainerID = testProject, testProject
	}
	return caller
}

// fuzzNarrowed is the same credential with more limits, never fewer.
func fuzzNarrowed(caller Caller, bits uint8) Caller {
	flag := func(position uint) bool { return bits&(1<<position) != 0 }
	caller.ReadOnly = caller.ReadOnly || flag(0)
	caller.Restricted = caller.Restricted || flag(1)
	caller.NonSession = caller.NonSession || flag(2)
	if caller.BoundProjectID == "" && flag(3) {
		caller.BoundProjectID, caller.BoundContainerID = testProject, testProject
	}
	if caller.BoundProjectID == "" && flag(4) {
		caller.BoundProjectID, caller.BoundContainerID = otherProject, otherProject
	}
	return caller
}

func fuzzResource(row routepolicy.Row, pick uint8) Resource {
	switch pick % 4 {
	case 1:
		return Resource{}
	case 2:
		return Resource{Unavailable: true}
	case 3:
		return Resource{Kind: KindNone}
	}
	return resourceFor(row)
}

// fuzzGrants are a role and a custom allow chosen by the bits.
func fuzzGrants(t testing.TB, bits uint8) []iam.Grant {
	grants := grantsOf(orgRoles[int(bits)%len(orgRoles)])
	if bits&0x08 != 0 {
		grants = append(grants, fuzzCustom(t, "pol-allow", `{"version":1,"statements":[{"effect":"allow","actions":["project:*","database:*","app:*"],"resources":["*"]}]}`))
	}
	return grants
}

func fuzzCustom(t testing.TB, id, document string) iam.Grant {
	grant, err := customOf(id, document)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

func customOf(id, document string) (iam.Grant, error) {
	doc, err := iam.ParseDocument([]byte(document))
	if err != nil {
		return iam.Grant{}, err
	}
	policy, err := iam.Compile(id, 1, doc)
	if err != nil {
		return iam.Grant{}, err
	}
	return iam.Grant{Policy: policy, Scope: iam.ScopeAll}, nil
}

func isTenantSessionRow(row routepolicy.Row) bool {
	return row.Auth == routepolicy.AuthSession && (row.Param == routepolicy.ParamProject || row.Param == routepolicy.ParamOrg)
}

func holdsNothingSpecial(caller Caller) bool {
	return !caller.Anonymous && !caller.PlatformAdmin && len(caller.Capabilities) == 0
}

// Whatever the route, the credential, the resource and the grants, the decision never panics, and:
// with no grants a signed-in caller who is no platform admin is never allowed on a tenant route; adding a
// deny never allows more; and narrowing the credential never allows more.
func FuzzDecideInvariants(f *testing.F) {
	for _, seed := range []struct {
		row                  uint16
		method               uint8
		caller               uint16
		grants, narrow, kind uint8
	}{
		{0, 0, 0, 4, 0, 0}, {10, 1, 0x0004, 3, 1, 0}, {99, 0, 0x0100, 4, 8, 0}, {200, 4, 0x0210, 2, 3, 1},
		{300, 0, 0x0002, 1, 0, 3}, {7, 6, 0x0080, 0, 0, 2}, {45, 0, 0x0040, 4, 2, 0}, {120, 5, 0x0020, 3, 4, 0},
	} {
		f.Add(seed.row, seed.method, seed.caller, seed.grants, seed.narrow, seed.kind)
	}
	addEveryRow(f)
	f.Fuzz(func(t *testing.T, rowPick uint16, methodPick uint8, callerBits uint16, grantBits, narrowBits, kindPick uint8) {
		keys, index := fuzzRows(t)
		row := index[keys[int(rowPick)%len(keys)]]
		method := fuzzMethods[int(methodPick)%len(fuzzMethods)]
		caller, resource, grants := fuzzCaller(callerBits), fuzzResource(row, kindPick), fuzzGrants(t, grantBits)
		input := Input{Row: row, Method: method, Caller: caller, Resource: resource, Grants: grants, GrantsOrgID: resource.OrgID}
		base := Decide(input)
		checkNoGrantsNoAccess(t, input)
		checkDenyNeverWidens(t, input, base)
		checkNarrowingNeverWidens(t, input, base, narrowBits)
	})
}

// addEveryRow seeds each route of the table with a plain caller and no grants, with an admin narrowed to
// reads, and with an admin whose token is bound to another project, so the invariants run on every row
// before the fuzzer mutates anything.
func addEveryRow(f *testing.F) {
	keys, _ := fuzzRows(f)
	for i, key := range keys {
		method := uint8(0)
		for position, name := range fuzzMethods {
			if name == key.Method {
				method = uint8(position)
			}
		}
		f.Add(uint16(i), method, uint16(0), uint8(0), uint8(0), uint8(0))
		f.Add(uint16(i), method, uint16(0), uint8(3), uint8(1), uint8(0))
		f.Add(uint16(i), method, uint16(0), uint8(3), uint8(8), uint8(0))
		f.Add(uint16(i), method, uint16(0x0200), uint8(3), uint8(16), uint8(0))
	}
}

func checkNoGrantsNoAccess(t *testing.T, input Input) {
	input.Grants = nil
	if isTenantSessionRow(input.Row) && holdsNothingSpecial(input.Caller) && input.Row.Permission == "" && Decide(input).Allowed {
		t.Fatalf("no grants, and %s %s was allowed to %+v", input.Method, input.Row.Pattern, input.Caller)
	}
}

func checkDenyNeverWidens(t *testing.T, input Input, base Decision) {
	denied := `{"version":1,"statements":[{"effect":"deny","actions":["project:*","database:*","app:*","site:*"],"resources":["*"]}]}`
	if input.Row.Action != "" {
		denied = `{"version":1,"statements":[{"effect":"deny","actions":["` + string(input.Row.Action) + `"],"resources":["*"]}]}`
	}
	deny, err := customOf("pol-deny", denied)
	if err != nil {
		return
	}
	input.Grants = append(append([]iam.Grant{}, input.Grants...), deny)
	after := Decide(input)
	if after.Allowed && !base.Allowed {
		t.Fatalf("adding a deny allowed %s %s: %+v", input.Method, input.Row.Pattern, input.Caller)
	}
	if input.Row.Action != "" && isTenantSessionRow(input.Row) && holdsNothingSpecial(input.Caller) && after.Allowed {
		t.Fatalf("a deny on its own action %s did not refuse %s %s: %+v", input.Row.Action, input.Method, input.Row.Pattern, input.Caller)
	}
}

func checkNarrowingNeverWidens(t *testing.T, input Input, base Decision, narrowBits uint8) {
	input.Caller = fuzzNarrowed(input.Caller, narrowBits)
	if Decide(input).Allowed && !base.Allowed {
		t.Fatalf("narrowing the credential allowed %s %s: %+v", input.Method, input.Row.Pattern, input.Caller)
	}
}
