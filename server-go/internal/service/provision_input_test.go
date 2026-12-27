package service

import (
	"errors"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

func supportedMajor(t *testing.T) string {
	t.Helper()
	majors := config.PostgresMajors()
	if len(majors) == 0 {
		t.Skip("no postgres major in the catalogue")
	}
	return majors[0]
}

// EXC-555: the owner name is written into pg_hba trust lines, so a name that
// adds tokens there would hand out passwordless access.
func TestValidateRefusesAnUnsafeMasterUsername(t *testing.T) {
	for _, name := range []string{"all 0.0.0.0/0 trust #", "postgres", "pg_read_all_data", "Owner"} {
		req := provisionRequest(supportedMajor(t))
		req.MasterUsername = name
		err := validateProvisioningRequest(req)
		if err == nil || !strings.Contains(err.Error(), "masterUsername") {
			t.Errorf("%q: got %v, want a masterUsername refusal", name, err)
		}
	}
	req := provisionRequest(supportedMajor(t))
	req.MasterUsername = "owner_doc"
	if err := validateProvisioningRequest(req); err != nil {
		t.Errorf("plain owner refused: %v", err)
	}
}

func TestValidateRefusesTagsThatAreNotKubernetesLabels(t *testing.T) {
	for key, value := range map[string]string{
		"bad key":               "v",
		"team":                  "has space",
		"":                      "v",
		"cnpg.io/cluster":       "x",
		"kubernetes.io/name":    "x",
		strings.Repeat("k", 64): "v",
		"ok":                    strings.Repeat("v", 64),
	} {
		req := provisionRequest(supportedMajor(t))
		req.Tags = map[string]string{key: value}
		err := validateProvisioningRequest(req)
		if err == nil || !strings.Contains(err.Error(), "tag") {
			t.Errorf("tag %q=%q: got %v, want a tag refusal", key, value, err)
		}
	}
	req := provisionRequest(supportedMajor(t))
	req.Tags = map[string]string{"team": "billing", "example.com/env": "prod-1", "empty": ""}
	if err := validateProvisioningRequest(req); err != nil {
		t.Errorf("valid tags refused: %v", err)
	}
}

func TestValidateCountsProjectNameInCharacters(t *testing.T) {
	req := provisionRequest(supportedMajor(t))
	req.ProjectName = strings.Repeat("é", 100)
	if err := validateProvisioningRequest(req); err != nil {
		t.Errorf("100 characters refused: %v", err)
	}
	req.ProjectName = strings.Repeat("a", 101)
	if err := validateProvisioningRequest(req); err == nil {
		t.Error("101 characters accepted")
	}
}

// EXC-604: an owner named after a platform role would be adopted by the
// platform's create-if-absent step and filed as the project's own login.
func TestValidateRefusesAPlatformRoleAsMasterUsername(t *testing.T) {
	for _, name := range []string{"excalibase_app", "auth_admin", "cdc_watcher", "documentdb_gateway", "cnpg_pooler"} {
		req := provisionRequest(supportedMajor(t))
		req.MasterUsername = name
		if err := validateProvisioningRequest(req); err == nil || !strings.Contains(err.Error(), "masterUsername") {
			t.Errorf("%q: got %v, want a masterUsername refusal", name, err)
		}
	}
}

// The database name reaches psql's -d, which reads "host=..." or a URI as
// connection settings; only a plain identifier is accepted.
func TestValidateRefusesADatabaseNameThatIsNotAPlainIdentifier(t *testing.T) {
	for _, name := range []string{"host=attacker.example user=x", "postgresql://x@y/z", "Shop", "my-db", "1db", strings.Repeat("a", 64)} {
		req := provisionRequest(supportedMajor(t))
		req.DatabaseName = name
		if err := validateProvisioningRequest(req); err == nil || !strings.Contains(err.Error(), "databaseName") {
			t.Errorf("%q: got %v, want a databaseName refusal", name, err)
		}
	}
	req := provisionRequest(supportedMajor(t))
	req.DatabaseName = "shop_db"
	if err := validateProvisioningRequest(req); err != nil {
		t.Errorf("plain database name refused: %v", err)
	}
}

// EXC-1341: every login of a MySQL database with an underscore in its name is refused by the server.
func TestValidateRefusesAnUnderscoreInAMySQLDatabaseNameOnly(t *testing.T) {
	req := domain.ProvisioningRequest{DBType: domain.MySQL, DatabaseName: "my_shop"}
	if err := validateMySQLDatabaseRequest(req); !errors.Is(err, domain.ErrMySQLDatabaseName) || !strings.Contains(err.Error(), "myshop") {
		t.Fatalf("got %v, want a refusal that shows a name that works", err)
	}
	req.DatabaseName = "myshop"
	if err := validateMySQLDatabaseRequest(req); err != nil {
		t.Fatalf("myshop refused: %v", err)
	}
}
