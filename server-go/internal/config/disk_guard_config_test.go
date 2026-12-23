package config

import "testing"

func TestTheDiskGuardIsOnUnlessSwitchedOff(t *testing.T) {
	t.Setenv("EXCALIBASE_DISK_GUARD_ENABLED", "")
	if !DiskGuardEnabled() {
		t.Fatal("off by default")
	}
	t.Setenv("EXCALIBASE_DISK_GUARD_ENABLED", "false")
	if DiskGuardEnabled() {
		t.Fatal("not switched off")
	}
}
