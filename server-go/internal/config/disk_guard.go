package config

// DiskGuardEnabled is off only when the platform's operator switches the disk guard off: it then lifts
// every read-only hold it made and does nothing else.
func DiskGuardEnabled() bool { return envBool("EXCALIBASE_DISK_GUARD_ENABLED", true) }
