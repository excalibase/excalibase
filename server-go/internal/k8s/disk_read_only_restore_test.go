package k8s

import (
	"testing"
	"time"
)

// A restore in place rebuilds the cluster from the running one. The data it brings back may be from before
// the platform's own logins were exempted, and it is not the data that filled the disk.
func TestBuildInPlaceRecoveryDoesNotCarryTheReadOnlyHold(t *testing.T) {
	live := WithDiskReadOnly(liveCluster(t), DiskReadOnly{Since: time.Now()})

	got, err := BuildInPlaceRecovery(live, nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, held := ReadDiskReadOnly(got); held {
		t.Error("the hold's note travelled")
	}
	spec, _ := got.Object["spec"].(map[string]interface{})
	if value, present := postgresParameters(spec)[readOnlyParameter]; present {
		t.Errorf("read-only travelled: %v", value)
	}
	if _, held := ReadDiskReadOnly(live); !held {
		t.Error("the running cluster was changed")
	}
}

// A new project made from another one's settings takes only what a customer may set.
func TestTenantParametersDoNotIncludeReadOnly(t *testing.T) {
	held := WithDiskReadOnly(liveCluster(t), DiskReadOnly{Since: time.Now()})
	if value, present := TenantParameters(held)[readOnlyParameter]; present {
		t.Errorf("a copy would take %v", value)
	}
}
