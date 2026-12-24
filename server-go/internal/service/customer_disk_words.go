package service

import (
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// What a full disk does to a Postgres database, per plan; MySQL has a warning of its own. Only a
// Free Postgres on Kubernetes is turned read-only before it is full; a very fast writer can still get there first.
const (
	fullStops = "When the disk is full the database stops and your app cannot use it"
	fullHeld  = "When the disk is nearly full your database turns read-only: your app can read but not write. If it fills very " +
		"fast, the database can stop, and may stay stopped: contact us then"

	roomByDeleting = "drop or truncate a table you no longer need, or run VACUUM FULL after deleting data (deleting alone " +
		"frees no disk)"
	roomByDropping = "drop a collection you no longer need (deleting single documents does not free disk space)"

	diskAdviceFormatEnd = ", or move the database to a plan with a bigger disk. This needs you: nothing is deleted for you. " +
		"Before a big import, check how much room is free.\n"
)

func whatAFullDiskDoes(inst *domain.DatabaseInstance) string {
	if inst.Tier == domain.Free && inst.DeploymentMode != domain.ModeDocker && config.DiskGuardEnabled() {
		return fullHeld
	}
	return fullStops
}

func diskWarningAdvice(inst *domain.DatabaseInstance) string {
	room := roomByDeleting
	if inst.DocumentDB {
		room = roomByDropping
	}
	return "What to do\nPlease " + room + diskAdviceFormatEnd
}
