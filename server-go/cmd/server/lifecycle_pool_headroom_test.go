package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

// operationLockConns is the most lifecycle-pool connections one project
// operation holds at once: its lease, plus the function-secrets lock (deletion)
// or the storage budget's (resize, restore) while it works (EXC-914).
const operationLockConns = 2

// Snapshot exports may take up to snapshotExportCap of the lifecycle pool, each
// for a whole dump. Whatever the pool size, the rest must still let one
// operation hold everything it needs, or a full house of exports starves every
// pause, resize and deletion on the replica.
func TestExportsLeaveTheLifecyclePoolRoomForAnOperation(t *testing.T) {
	for pool := config.MinPlatformDBMaxConns; pool <= 400; pool++ {
		lockPool := pgstore.LifecycleLockConns(pool)
		exports := snapshotExportCap(pool)
		if exports >= lockPool {
			t.Fatalf("pool %d: %d exports fill the whole lifecycle pool of %d", pool, exports, lockPool)
		}
		if free := lockPool - exports; free < operationLockConns {
			t.Fatalf("pool %d: %d exports leave %d of %d lifecycle connections, an operation needs %d",
				pool, exports, free, lockPool, operationLockConns)
		}
	}
}

// The smallest pool the control plane accepts is the tightest case.
func TestTheSmallestPlatformPoolStillFitsAnOperationBesideAnExport(t *testing.T) {
	pool := config.MinPlatformDBMaxConns
	if got := pgstore.LifecycleLockConns(pool) - snapshotExportCap(pool); got < operationLockConns {
		t.Fatalf("pool %d leaves %d lifecycle connections beside one export, want %d", pool, got, operationLockConns)
	}
}
