package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	// memoryRestartMetric is the alert a database that was killed for lack of memory raises (EXC-1144).
	memoryRestartMetric = "databaseMemoryRestart"
	// readOnlyMetric is a database held read-only because its disk is nearly full (EXC-1046); the uploads
	// one is the same hold when backups that could not be uploaded filled the disk.
	readOnlyMetric        = "database.readOnly"
	readOnlyUploadsMetric = "database.readOnly.uploads"
	// readOnlyRescuedMetric is the hold of a database that was given its one extra gigabyte.
	readOnlyRescuedMetric = "database.readOnly.rescued"
	documentSecondOpening = "After it was opened once this way, it opens again after deleting documents only when your " +
		"data takes less room than at the last opening; dropping collections and a bigger disk always work."
	// secondOpening is the honest limit of opening a database again after a DELETE.
	secondOpening = "After it was opened once this way, it opens again after a DELETE only when your data takes less room " +
		"than at the last opening; dropping or emptying tables and a bigger disk always work."
	readOnlyMessage         = "The database is read-only because its disk is nearly full. Reading data and signing in to your app still work; writing is refused"
	documentReadOnlyMessage = "The database is read-only because its disk is nearly full. Reading data, signing in to your app, " +
		"deleting and dropping still work; adding and changing data is refused"
	readOnlyUploadsReason = "The database is read-only because files of ours, not your data, filled its disk. " +
		"This is a problem on our side and we are working on it. Your data is safe; you do not need to delete anything"
	rescueAdded    = "We added 1 GB to its disk, once and free of charge"
	rescueNotData  = "Your plan is not bigger: the extra room is not for more data"
	rescueSentence = rescueAdded + ", so that you have room to delete data. " + rescueNotData
	// memoryRestartHold is how long that alert stays open after the last such restart.
	memoryRestartHold = 30 * time.Minute
	// usageMailAfter is how long a CPU or memory alert must have been open before its owners are mailed.
	usageMailAfter     = 15 * time.Minute
	dailyClaimPrefix   = "daily:"
	outOfMemoryMessage = "Your database ran out of memory and restarted; your data is kept. " +
		"Run fewer connections or heavy queries at once, or move to a bigger size"
	databaseDiskMessage = "The database disk is over %.0f%% full, counting your data and the files waiting " +
		"to be uploaded as backups. %s"
	mysqlDiskMessage = "Your MySQL database disk is over %.0f%% full (data and change logs). When it is full, " +
		"writes fail; reading still works. Rows removed with DELETE give no disk space back: MySQL keeps their room " +
		"inside the table. A very large DELETE first needs more disk. To free space, drop tables you do not need, or " +
		"empty them with TRUNCATE TABLE. Dropping and emptying are both refused for a table that other tables refer to. OPTIMIZE TABLE " +
		"rebuilds a table smaller after deleting rows from it. It needs room for a second copy of that table. " +
		"%sNeed help? Contact support"
	oomReason = "OOMKilled"
)

// noticeKind says how one alert metric reaches the customer.
type noticeKind struct {
	// tag is the mail's kind; empty for a metric that is never mailed to customers by this notifier.
	tag string
	// after is how long the alert must have been open before it is mailed.
	after time.Duration
	// daily limits the mail to one a day for each project, whatever the alerts.
	daily bool
	// closeWhenDeleted is a metric that outlives a pause and closes only with its project.
	closeWhenDeleted bool
	// sampled is a metric the metrics loop raises from a sample, so a project that is gone or paused must close it.
	sampled bool
}

func noticeKindOf(metric string) noticeKind {
	switch {
	case strings.HasPrefix(metric, "disk.usage."):
		return noticeKind{tag: "database-disk", sampled: true}
	case isReadOnlyMetric(metric):
		return noticeKind{tag: "database-read-only", closeWhenDeleted: true, daily: true}
	case strings.HasPrefix(metric, uploadsMetric):
		return noticeKind{tag: "database-disk"}
	case metric == connectionsMetric:
		return noticeKind{tag: "database-connections", sampled: true}
	case metric == strangersMetric:
		// A stranger can come and go all day: one mail a day says it.
		return noticeKind{tag: "database-strangers", daily: true, sampled: true}
	case metric == cpuMetric:
		return noticeKind{tag: "database-cpu", after: usageMailAfter, daily: true, sampled: true}
	case metric == memoryMetric:
		return noticeKind{tag: "database-memory", after: usageMailAfter, daily: true, sampled: true}
	case metric == memoryRestartMetric:
		return noticeKind{tag: "database-memory-restart", sampled: true}
	}
	return noticeKind{}
}

func isReadOnlyMetric(metric string) bool {
	return metric == readOnlyMetric || metric == readOnlyUploadsMetric || metric == readOnlyRescuedMetric
}

// ReadOnly keeps the project's read-only warning in step with the hold: one alert, so one mail, for as
// long as the database is held.
func (n *CustomerDiskNotices) ReadOnly(ctx context.Context, inst *domain.DatabaseInstance, held, uploads, rescued bool) {
	readCtx, cancel := context.WithTimeout(ctx, diskReadBudget)
	open, err := n.alerts.OpenForProject(readCtx, inst.ProjectID)
	cancel()
	if err != nil {
		log.Printf("customer disk notice: project %s: read its open alerts: %v", inst.ProjectID, err)
		return
	}
	// A database held again is no longer "writing works up to": the next opening tells its own figure.
	if held {
		n.alerts.TrackAmong(open, inst.ProjectID, diskOverPlanMetric, false, nil)
	}
	metric, message := readOnlyKind(uploads, rescued, inst.DocumentDB)
	if inst.DBType == domain.MySQL && metric == readOnlyMetric {
		message += mysqlReadOnlyWayOut
	}
	for _, other := range []string{readOnlyMetric, readOnlyRescuedMetric, readOnlyUploadsMetric} {
		// One hold is one mail: the kind it started as stays, unless whose doing it is changes.
		sameCause := (other == readOnlyUploadsMetric) == (metric == readOnlyUploadsMetric)
		if other != metric && sameCause && held && findAlert(open, other) != nil {
			return
		}
		if other != metric {
			n.alerts.TrackAmong(open, inst.ProjectID, other, false, nil)
		}
	}
	n.alerts.TrackAmong(open, inst.ProjectID, metric, held, func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, metric, inst.ProjectID, n.now().UnixNano()),
			Severity: alertSeverityCritical, Message: message,
		}
	})
}

// readOnlyKind is which warning a hold raises; rescued says the database was given its extra gigabyte.
func readOnlyKind(uploads, rescued, documentDB bool) (metric, message string) {
	switch {
	case uploads:
		return readOnlyUploadsMetric, readOnlyUploadsReason
	case rescued:
		return readOnlyRescuedMetric, readOnlyMessageFor(documentDB) + ". " + rescueSentenceFor(documentDB)
	}
	return readOnlyMetric, readOnlyMessageFor(documentDB)
}

// tooYoung is a notice that has not been open as long as its kind waits before it is mailed: a figure that
// falls back in that time is never mailed. It is looked at again on the next pass.
func (n *CustomerDiskNotices) tooYoung(alert domain.Alert) bool {
	after := noticeKindOf(alert.Metric).after
	return after > 0 && alert.Timestamp != nil && n.now().Sub(alert.Timestamp.Time) < after
}

// claimID is what a mail is claimed under. A notice of a daily kind is claimed per project and day, so that
// however many alerts the figure raises that day, each owner is mailed once.
func (n *CustomerDiskNotices) claimID(alert domain.Alert) string {
	if !noticeKindOf(alert.Metric).daily {
		return alert.ID
	}
	return fmt.Sprintf("%s%s/%s/%s", dailyClaimPrefix, claimedState(alert.Metric), alert.ProjectID, n.now().UTC().Format(time.DateOnly))
}

// claimedState is what a daily mail is about. Every kind of read-only hold is the same news to the owner,
// but for the one that asks nothing of them.
func claimedState(metric string) string {
	if metric == readOnlyRescuedMetric {
		return readOnlyMetric
	}
	return metric
}

func noticeSubject(inst *domain.DatabaseInstance, alert domain.Alert, still bool) string {
	name := cleanName(inst.ProjectName)
	switch alert.Metric {
	case readOnlyMetric, readOnlyUploadsMetric, readOnlyRescuedMetric:
		return fmt.Sprintf("Your database %q is now read-only", name)
	case connectionsMetric:
		return fmt.Sprintf("Your database %q is using over 90%% of its connections", name)
	case strangersMetric:
		return fmt.Sprintf("Your database %q can refuse new logins: connections that never sign in fill it", name)
	case cpuMetric:
		return fmt.Sprintf("Your database %q has used over 90%% of its CPU for 15 minutes", name)
	case memoryMetric:
		return fmt.Sprintf("Your database %q has used over 90%% of its memory for 15 minutes", name)
	case memoryRestartMetric:
		return fmt.Sprintf("Your database %q restarted because it ran out of memory", name)
	}
	return diskSubject(inst, alert, still)
}

// noticeWords are the parts of a mail that depend on the kind.
type noticeWords struct{ now, advice, footer string }

const (
	mysqlReadOnlyWayOut = ". DROP TABLE and TRUNCATE TABLE still work and give disk space back. Dropping and " +
		"emptying are both refused for a table that other tables refer to. DELETE gives no disk space back. A very large DELETE first " +
		"needs more disk"
	onceAtTheLevel     = "We send each of these once when the level is crossed, not on every check."
	oneADay            = "We send at most one of these a day for each database, not on every check."
	readOnlyStillWorks = "What still works\nReading your data, exporting it and signing in to your application. " +
		"Writing is refused until there is room again.\n\n"
	// needsYou follows what still works where the room is the customer's to make, not on a failure of ours.
	needsYou = "This needs you: nothing is deleted for you. If the disk fills up completely, the database can stop " +
		"and stay stopped: contact us then.\n\n"
	// backupFilesNote keeps the advice right when part of the disk is backup files on their way out.
	backupFilesNote = "Backup files waiting to be uploaded can take part of the disk too; that room comes back by " +
		"itself as they upload.\n"
	readOnlyAdvice = readOnlyStillWorks + needsYou + "What to do\nFree space, or move the database to a plan with a bigger disk. " +
		"To delete data, start your SQL in the Studio SQL editor with\n  SET TRANSACTION READ WRITE;\n" +
		"or run this in your own database client first\n  SET default_transaction_read_only = off;\n" +
		"DROP and TRUNCATE give the space back at once. Rows removed with DELETE leave their room inside the table; " +
		"that room is looked for about every 10 minutes, and not every delete frees enough. Do not run VACUUM FULL, " +
		"which needs room for a second copy of the table. The database takes writes again by itself. After you drop or " +
		"truncate tables, writing can take up to 10 minutes to come back. If it stays read-only, drop or empty tables, move to a bigger disk or write to support. " + secondOpening + " " + backupFilesNote
	// A MySQL database is held by its logins' rights: DELETE and DROP need no setting.
	mysqlReadOnlyAdvice = "What still works\nReading your data, exporting it and signing in to your application. " +
		"Adding and changing data is refused until there is room again.\n\nWhat to do\nDrop or empty (TRUNCATE TABLE) " +
		"whole tables you no longer need, or move the database to a plan with a bigger disk. These work as they are, " +
		"with no setting to change. Dropping and emptying are both refused for a table that other tables refer to. DELETE works too, " +
		"but gives no disk space back. MySQL keeps the room inside the table for new rows, so deleting rows may not be " +
		"enough. A very large DELETE first needs more disk. OPTIMIZE TABLE cannot be run while the database is " +
		"read-only. If a table has a trigger that writes on delete, drop the trigger first. The database takes writes again " +
		"by itself. After you drop or empty tables, writing can take up to 10 minutes to come back.\n"
	// A MongoDB client cannot switch the hold off, but gateway 0.117.0 takes deleteOne, deleteMany, drop and
	// dropDatabase through it; inserts, updates and findOneAndDelete are refused (EXC-1225).
	documentReadOnlyAdvice = "What still works\nReading your data, exporting it and signing in to your application. " +
		"Deleting documents and dropping collections work too. Adding and changing data is refused until there is room again.\n\n" +
		needsYou + "What to do\nWith your MongoDB client or on the Documents page in Studio, drop a collection you no longer need, " +
		"or move the database to a plan with a bigger disk. Dropping gives the space back at once. Documents removed with " +
		"deleteOne or deleteMany leave their room inside the collection; that room is looked for about every 10 minutes, and " +
		"not every delete frees enough. findOneAndDelete is refused. A very large delete first needs more disk. The database " +
		"takes writes again by itself. After you drop collections, writing can take up to 10 minutes to come back. If it stays " +
		"read-only, drop more, move to a bigger disk or write to support. " + documentSecondOpening + " " + backupFilesNote
	readOnlyUploadsAdvice = readOnlyStillWorks + "What to do\nNothing. This is a problem on our side: we have been told and are " +
		"working on it. You do not need to delete anything.\n"
	onceForThisHold = "We send at most one of these a day for each database."
)

// readOnlyMessageFor is the alert's own line: a document database still takes deletes and drops.
func readOnlyMessageFor(documentDB bool) string {
	if documentDB {
		return documentReadOnlyMessage
	}
	return readOnlyMessage
}

func rescueSentenceFor(documentDB bool) string {
	if documentDB {
		return rescueAdded + ". " + rescueNotData
	}
	return rescueSentence
}

// A paid plan's disk can be made larger; a Free database moves to a plan that has a bigger one.
const (
	dataDiskAdvice = "What to do\nDrop or empty what you no longer need, or " + biggerPlanWayOut +
		". Rows removed with DELETE leave their room inside the table, which new rows use again.\n"
	documentDataDiskAdvice = "What to do\nDrop a collection you no longer need, or " + biggerPlanWayOut +
		". Deleted documents leave their room inside the collection, which new documents use again.\n"
	biggerPlanWayOut = "move the database to a plan with a bigger disk"
	largerDiskWayOut = "make the disk larger, up to the largest your plan allows"
	// MySQL runs the same connection limit on every plan.
	connectionsPlanWayOut = ", or move the database to a plan that allows more connections"
)

func noticeText(alert domain.Alert, inst *domain.DatabaseInstance) noticeWords {
	words := noticeTextByPlan(alert, inst)
	// The warning of an older disk, measured as a whole, keeps its own words (EXC-1225).
	if words.advice == diskWarningAdvice(inst) {
		return words
	}
	// A single host has no plan disk to move to or grow: the control plane refuses both (EXC-1244).
	if inst.DeploymentMode == domain.ModeDocker {
		words.advice = strings.ReplaceAll(words.advice, ", or "+biggerPlanWayOut, "")
		return words
	}
	if inst.Tier == domain.Standard || inst.Tier == domain.Enterprise {
		words.advice = strings.ReplaceAll(words.advice, biggerPlanWayOut, largerDiskWayOut)
	}
	return words
}

func noticeTextByPlan(alert domain.Alert, inst *domain.DatabaseInstance) noticeWords {
	documentDB := inst.DocumentDB
	readOnly := readOnlyAdvice
	if documentDB {
		readOnly = documentReadOnlyAdvice
	}
	if inst.DBType == domain.MySQL {
		readOnly = mysqlReadOnlyAdvice
	}
	value := func(format string) string {
		if alert.Value == nil {
			return ""
		}
		return fmt.Sprintf(format, *alert.Value)
	}
	switch alert.Metric {
	case readOnlyMetric:
		return noticeWords{advice: readOnly, footer: onceForThisHold}
	case readOnlyRescuedMetric:
		// The alert's own message, above the advice, tells of the extra gigabyte.
		return noticeWords{advice: readOnly, footer: onceForThisHold}
	case readOnlyUploadsMetric:
		return noticeWords{advice: readOnlyUploadsAdvice, footer: onceForThisHold}
	case connectionsMetric:
		morePlan := connectionsPlanWayOut
		if inst.DBType == domain.MySQL {
			morePlan = ""
		}
		return noticeWords{
			now: "The database has " + value("%.0f%%") + " of its connections in use now.",
			advice: "What to do\nClose connections you no longer use, or share a few through a connection pool in your application" +
				morePlan + ". At 100% new connections are refused.\n",
			footer: onceAtTheLevel,
		}
	case strangersMetric:
		return noticeWords{advice: strangersAdvice(inst), footer: oneADay}
	case cpuMetric:
		return noticeWords{
			now: value("The database uses %.0f%% of its CPU now."),
			advice: "What to do\nLook for slow queries in Studio, or move the database to a bigger size. " +
				"A database that has no CPU left answers slowly.\n",
			footer: oneADay,
		}
	case memoryMetric:
		return noticeWords{
			now: value("The database uses %.0f%% of its memory now."),
			advice: "What to do\nLook for slow or heavy queries in Studio and for many open connections, or move the database to a bigger size. " +
				"A database that runs out of memory is restarted.\n",
			footer: oneADay,
		}
	case memoryRestartMetric:
		return noticeWords{
			advice: "Connections that were open were dropped, so your application has to connect again.\n",
			footer: "We send one of these when it happens, not for every restart that follows within half an hour.",
		}
	}
	// The line the customer knows (80 or 90), not the reading that crossed it: a reading of 81 under an alert named 80 reads as a mistake.
	diskNow := ""
	// The warning of a database over its plan's disk says all of it itself.
	if alert.Metric == diskOverPlanMetric {
		return noticeWords{footer: onceAtTheLevel}
	}
	if alert.Threshold != nil {
		diskNow = fmt.Sprintf("The disk is over %.0f%% full now.", *alert.Threshold)
	}
	// The MySQL warning says itself what a full disk does and what to do.
	if inst.DBType == domain.MySQL {
		return noticeWords{now: diskNow, footer: onceAtTheLevel}
	}
	// A database with room is warned of its own data (EXC-1260): it turns read-only long before its
	// volume fills, and nothing that needs room for a second copy of a table is advised there.
	if strings.HasPrefix(alert.Message, dataDiskPrefix) {
		advice := dataDiskAdvice
		if documentDB {
			advice = documentDataDiskAdvice
		}
		return noticeWords{now: diskNow, advice: advice, footer: onceAtTheLevel}
	}
	return noticeWords{now: diskNow, advice: diskWarningAdvice(inst), footer: onceAtTheLevel}
}

// DatabaseRestartSource reads how a project's database containers have been running.
type DatabaseRestartSource interface {
	DatabaseContainerStates(ctx context.Context, namespace string) ([]k8s.ContainerCrash, error)
}

// SetRestartSource makes every sample also read whether the project's database was killed for lack of memory.
func (s *MetricsService) SetRestartSource(source DatabaseRestartSource) { s.restarts = source }

func (s *MetricsService) tellCustomerOfRestart(ctx context.Context, inst *domain.DatabaseInstance) {
	if s.diskNotices == nil {
		return
	}
	if states, read := s.databaseContainers(ctx, inst); read {
		s.diskNotices.MemoryRestarts(ctx, inst, states)
	}
}

// databaseContainers reads the database's containers in the cluster; read is false when there is nothing to
// go by.
func (s *MetricsService) databaseContainers(ctx context.Context, inst *domain.DatabaseInstance) (states []k8s.ContainerCrash, read bool) {
	if s.restarts == nil || inst.Namespace == "" || inst.DeploymentMode == domain.ModeDocker {
		return nil, false
	}
	states, err := s.restarts.DatabaseContainerStates(ctx, inst.Namespace)
	if err != nil {
		log.Printf("metrics sampler: read the database containers of %s: %v", inst.ProjectID, err)
		return nil, false
	}
	return states, true
}

// MemoryRestarts takes one reading of the project's database containers. A container whose last run was
// ended by the out-of-memory killer within the last half hour opens one alert, which closes half an hour after
// the newest such restart. The time is the one the pod records, so a new leader raises or closes it the same way.
// A project's containers that could not be read leave the alert as it is (the caller does not call).
func (n *CustomerDiskNotices) MemoryRestarts(ctx context.Context, inst *domain.DatabaseInstance, states []k8s.ContainerCrash) {
	if ctx.Err() != nil {
		return
	}
	now := n.now()
	killed := false
	for _, state := range states {
		exit := state.LastExit
		if exit != nil && !state.Deleting && exit.Reason == oomReason && now.Sub(exit.FinishedAt) < memoryRestartHold {
			killed = true
		}
	}
	readCtx, cancel := context.WithTimeout(ctx, diskReadBudget)
	open, err := n.alerts.OpenForProject(readCtx, inst.ProjectID)
	cancel()
	if err != nil {
		log.Printf("customer notice: project %s: read its open alerts: %v", inst.ProjectID, err)
		return
	}
	n.alerts.TrackAmong(open, inst.ProjectID, memoryRestartMetric, killed, func() domain.Alert {
		return domain.Alert{
			ID:       fmt.Sprintf(diskAlertIDFormat, memoryRestartMetric, inst.ProjectID, now.UnixNano()),
			Severity: alertSeverityCritical, Message: outOfMemoryMessage,
			Timestamp: &domain.FlexTime{Time: now},
		}
	})
}

// strangersAdvice names the one remedy: who may reach the port. A bigger plan or a pool does not help here.
func strangersAdvice(inst *domain.DatabaseInstance) string {
	still := "Your data is safe: nobody signed in this way. Connections of yours that are already open keep working.\n"
	if inst.DeploymentMode == domain.ModeDocker {
		return "What to do\nLimit the database's port in this server's firewall to the addresses that need it. " +
			"New logins usually work again within a minute or two. " + still
	}
	return "What to do\nIn Studio, open the database's Connect tab. Under \"From the internet\", untick \"Allow any address\", " +
		"add the addresses that need it and save, or close the public port. New logins usually work again within a minute or two. " + still
}
