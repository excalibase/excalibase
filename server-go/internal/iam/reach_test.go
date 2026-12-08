package iam

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestReachesOwnerSeesOwnerOnlyActionsThroughEveryPattern(t *testing.T) {
	cases := map[string]bool{
		`{"effect":"allow","actions":["org:Delete"],"resources":["*"]}`:      true,
		`{"effect":"allow","actions":["*"],"resources":["project/prj-a/*"]}`: true,
		`{"effect":"allow","actions":["org:*"],"resources":["*"]}`:           true,
		`{"effect":"allow","actions":["app:Get"],"resources":["*"]}`:         false,
		`{"effect":"deny","actions":["org:Delete"],"resources":["*"]}`:       false,
		`{"effect":"allow","actions":["database:Delete"],"resources":["*"]}`: false,
	}
	for statement, want := range cases {
		doc, err := ParseDocument([]byte(`{"version":1,"statements":[` + statement + `]}`))
		if err != nil {
			t.Fatal(err)
		}
		policy, err := Compile("probe", 1, doc)
		if err != nil {
			t.Fatal(err)
		}
		if got := policy.ReachesOwner(); got != want {
			t.Errorf("%s: ReachesOwner = %v, want %v", statement, got, want)
		}
	}
	owner, _ := ManagedForRole(domain.OrgRoleOwner)
	admin, _ := ManagedForRole(domain.OrgRoleAdmin)
	if !owner.ReachesOwner() || admin.ReachesOwner() {
		t.Error("OwnerAccess must reach owner level and AdminAccess must not")
	}
}
