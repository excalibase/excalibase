package pgroles

import (
	"strings"
	"testing"
)

func TestPlatformAccessSQLGrantsNoTriggerAndNothingToPublic(t *testing.T) {
	sql := PlatformAccessSQL("owner_app")

	if strings.Contains(sql, "REFERENCES, TRIGGER") || strings.Contains(sql, "GRANT ALL ON TABLE") {
		t.Fatal("the platform login must not get TRIGGER on the owner's tables")
	}
	if !strings.Contains(sql, "'SELECT, INSERT, UPDATE, DELETE, TRUNCATE'") {
		t.Fatal("the table privileges are not the ones the owner gets")
	}
	if strings.Contains(sql, "TO PUBLIC") {
		t.Fatal("nothing may be granted to PUBLIC")
	}
}

func TestPlatformAccessSQLCarriesTheOwnerAsHexOnly(t *testing.T) {
	const owner = "o'wner$fn$"

	sql := PlatformAccessSQL(owner)

	if strings.Contains(sql, owner) || !strings.Contains(sql, textLiteral(owner)) {
		t.Fatal("the owner name must reach the SQL as a text literal only")
	}
}

func TestOwnerAccessSQLSharesBothWays(t *testing.T) {
	if !strings.HasSuffix(OwnerAccessSQL("owner_app"), PlatformAccessSQL("owner_app")) {
		t.Fatal("registration must also give the platform login the owner's tables")
	}
}
