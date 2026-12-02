package domain

import "testing"

func TestNewInfraNamesDerivesEveryNameFromTheKey(t *testing.T) {
	names := NewInfraNames("db-abc123")
	want := InfraNames{
		ClusterName: "db-abc123", VaultKey: "db-abc123", CDCKey: "db-abc123",
		BackupPrefix: "db-abc123", SecretPrefix: "db-abc123", HostLabel: "db-abc123",
	}
	if names != want {
		t.Fatalf("got %+v want %+v", names, want)
	}
}

func TestInfraNamesValidateRefusesAnyEmptyName(t *testing.T) {
	full := NewInfraNames("proj-x")
	if err := full.Validate(); err != nil {
		t.Fatalf("full names refused: %v", err)
	}
	blanks := map[string]func(*InfraNames){
		"cluster": func(n *InfraNames) { n.ClusterName = "" },
		"vault":   func(n *InfraNames) { n.VaultKey = "" },
		"cdc":     func(n *InfraNames) { n.CDCKey = "" },
		"backup":  func(n *InfraNames) { n.BackupPrefix = "" },
		"secret":  func(n *InfraNames) { n.SecretPrefix = "" },
		"host":    func(n *InfraNames) { n.HostLabel = "" },
	}
	for label, blank := range blanks {
		names := full
		blank(&names)
		if err := names.Validate(); err == nil {
			t.Errorf("%s left empty was accepted", label)
		}
	}
}

func TestInfraNamesComposeEachObjectFromItsOwnStoredName(t *testing.T) {
	names := InfraNames{
		ClusterName: "cl", VaultKey: "vt", CDCKey: "cd",
		BackupPrefix: "bk", SecretPrefix: "sc", HostLabel: "hl",
	}
	cases := map[string]string{
		names.PostgresCluster():       "cl-postgres",
		names.PostgresPrimaryPod():    "cl-postgres-1",
		names.PostgresPod(3):          "cl-postgres-3",
		names.PostgresService("rw"):   "cl-postgres-rw",
		names.PostgresService("ro"):   "cl-postgres-ro",
		names.PostgresOwnerSecret():   "sc-postgres-app",
		names.PostgresCASecret():      "sc-postgres-ca",
		names.PostgresPublicService(): "hl-postgres-public",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}
