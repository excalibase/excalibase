package handler

import (
	"fmt"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestAnUnfinishedMySQLUpgradeIsReadByTheCustomer(t *testing.T) {
	said := fmt.Sprintf(service.MySQLUpgradeUnfinishedFormat, "8.4.10")
	if got := publicFailureMessage(said); got != said {
		t.Errorf("message = %q, want %q", got, said)
	}
	if got := publicFailureMessage(said + ": pod mysql-0 on node-3"); got != "" {
		t.Errorf("an appended cause reached the customer: %q", got)
	}
}
