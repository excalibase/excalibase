package domain

import (
	"errors"
	"testing"
)

func TestInstanceKind_ADatabaseIsAPrimaryUnlessItNamesASource(t *testing.T) {
	primary := &DatabaseInstance{}
	if primary.IsReadReplica() || primary.KindOrDefault() != KindPrimary {
		t.Fatalf("an unset kind is a primary: %q", primary.KindOrDefault())
	}
	replica := &DatabaseInstance{Kind: KindReadReplica, SourceProjectID: "proj-src"}
	if !replica.IsReadReplica() {
		t.Fatal("a read replica must say so")
	}
}

func TestValidateReplicaKind_KindAndSourceAgree(t *testing.T) {
	for name, inst := range map[string]*DatabaseInstance{
		"replica without a source": {Kind: KindReadReplica},
		"primary with a source":    {Kind: KindPrimary, SourceProjectID: "p"},
		"unset with a source":      {SourceProjectID: "p"},
		"unknown kind":             {Kind: "STANDBY"},
		"replica of itself":        {ProjectID: "p", Kind: KindReadReplica, SourceProjectID: "p"},
	} {
		if err := ValidateReplicaKind(inst); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, inst := range map[string]*DatabaseInstance{
		"unset":   {},
		"primary": {Kind: KindPrimary},
		"replica": {Kind: KindReadReplica, SourceProjectID: "p"},
	} {
		if err := ValidateReplicaKind(inst); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
}

func TestAReplicaSourceMustBeTheOrgsOwnRunningPostgresPrimary(t *testing.T) {
	good := func() *DatabaseInstance {
		return &DatabaseInstance{ProjectID: "src", OrgID: "o1", DBType: PostgreSQL, Status: string(StatusActive)}
	}
	if err := ValidateReplicaSource(good(), "o1"); err != nil {
		t.Fatalf("a running primary of the org: %v", err)
	}
	cases := map[string]func(*DatabaseInstance){
		"another org":           func(i *DatabaseInstance) { i.OrgID = "o2" },
		"a replica itself":      func(i *DatabaseInstance) { i.Kind, i.SourceProjectID = KindReadReplica, "x" },
		"no database":           func(i *DatabaseInstance) { i.NoDatabase = true },
		"a mysql database":      func(i *DatabaseInstance) { i.DBType = MySQL },
		"a paused database":     func(i *DatabaseInstance) { i.Status = string(StatusPaused) },
		"a provisioning source": func(i *DatabaseInstance) { i.Status = "PROVISIONING" },
	}
	for name, change := range cases {
		source := good()
		change(source)
		if err := ValidateReplicaSource(source, "o1"); !errors.Is(err, ErrReplicaSourceUnsuitable) {
			t.Errorf("%s: %v, want unsuitable", name, err)
		}
	}
	if err := ValidateReplicaSource(nil, "o1"); !errors.Is(err, ErrReplicaSourceUnsuitable) {
		t.Errorf("no source: %v", err)
	}
}
