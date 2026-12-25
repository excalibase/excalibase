package domain

import "regexp"

// A MySQL backup job on Kubernetes is named after the project's cluster. A customer reads a manual run by the time
// it was taken and a scheduled one by its number, and may use either name (EXC-1070).
var (
	manualJobName    = regexp.MustCompile(`moco-backup-[a-z0-9-]+-manual-(\d{8})(\d{6})`)
	scheduledJobName = regexp.MustCompile(`moco-backup-[a-z0-9-]+-mysql-(\d+)`)
	shownManualID    = regexp.MustCompile(`^manual-(\d{8})-(\d{6})$`)
	shownScheduledID = regexp.MustCompile(`^scheduled-(\d+)$`)
)

// ShownBackupID is a backup id, or a sentence that names one, as a customer reads it.
func ShownBackupID(text string) string {
	text = manualJobName.ReplaceAllString(text, "manual-${1}-${2}")
	return scheduledJobName.ReplaceAllString(text, "scheduled-${1}")
}

// FiledBackupID is the name the backup a caller names is filed under; cronJob is the project's backup CronJob.
func FiledBackupID(id, cronJob string) string {
	if at := shownManualID.FindStringSubmatch(id); at != nil {
		return cronJob + "-manual-" + at[1] + at[2]
	}
	if number := shownScheduledID.FindStringSubmatch(id); number != nil {
		return cronJob + "-" + number[1]
	}
	return id
}
