package domain

import "testing"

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
