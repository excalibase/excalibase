package domain

import (
	"errors"
	"strings"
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

func TestAReplicaSourceMustBeARunningPostgresPrimary(t *testing.T) {
	good := func() *DatabaseInstance {
		return &DatabaseInstance{ProjectID: "src", OrgID: "o1", DBType: PostgreSQL, Status: string(StatusActive)}
	}
	if err := ValidateReplicaSource(good()); err != nil {
		t.Fatalf("a running primary of the org: %v", err)
	}
	cases := map[string]func(*DatabaseInstance){
		"a replica itself":      func(i *DatabaseInstance) { i.Kind, i.SourceProjectID = KindReadReplica, "x" },
		"no database":           func(i *DatabaseInstance) { i.NoDatabase = true },
		"a mysql database":      func(i *DatabaseInstance) { i.DBType = MySQL },
		"a paused database":     func(i *DatabaseInstance) { i.Status = string(StatusPaused) },
		"a provisioning source": func(i *DatabaseInstance) { i.Status = string(StatusProvisioning) },
	}
	for name, change := range cases {
		source := good()
		change(source)
		if err := ValidateReplicaSource(source); !errors.Is(err, ErrReplicaSourceUnsuitable) {
			t.Errorf("%s: %v, want unsuitable", name, err)
		}
	}
	if err := ValidateReplicaSource(nil); !errors.Is(err, ErrReplicaSourceUnsuitable) {
		t.Errorf("no source: %v", err)
	}
}

func TestReplicasComeFirstInTheirOwnOrder(t *testing.T) {
	list := []*DatabaseInstance{
		{ProjectID: "p1"},
		{ProjectID: "r1", Kind: KindReadReplica, SourceProjectID: "p1"},
		{ProjectID: "p2"},
		{ProjectID: "r2", Kind: KindReadReplica, SourceProjectID: "p2"},
	}
	var got []string
	for _, inst := range ReplicasFirst(list) {
		got = append(got, inst.ProjectID)
	}
	if want := "r1 r2 p1 p2"; strings.Join(got, " ") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
	if list[0].ProjectID != "p1" {
		t.Fatal("the caller's list was reordered")
	}
}

func TestReplicasFirstHandlesAMixOfAnySize(t *testing.T) {
	var list []*DatabaseInstance
	for i := 0; i < 20; i++ {
		inst := &DatabaseInstance{ProjectID: string(rune('a' + i))}
		if i%3 == 0 {
			inst.Kind, inst.SourceProjectID = KindReadReplica, "x"
		}
		list = append(list, inst)
	}
	seenPrimary := false
	ordered := ReplicasFirst(list)
	if len(ordered) != len(list) || len(list) != 20 {
		t.Fatalf("%d databases in, %d out, want all 20", len(list), len(ordered))
	}
	for _, inst := range ordered {
		if !inst.IsReadReplica() {
			seenPrimary = true
		} else if seenPrimary {
			t.Fatalf("replica %s after a primary", inst.ProjectID)
		}
	}
	if got := ReplicasFirst(nil); len(got) != 0 {
		t.Fatalf("nothing in, %v out", got)
	}
}
