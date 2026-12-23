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
	// readOnlyPaidMetric is the hold of a database on a paid plan, whose owner can grow the disk.
	readOnlyPaidMetric    = "database.readOnly.paid"
	readOnlyMessage       = "The database is read-only because its disk is nearly full. Reading data and signing in to your app still work; writing is refused"
	readOnlyUploadsReason = "The database is read-only because backup files could not be uploaded and filled its disk. " +
		"This is a problem on our side and we are working on it. Your data is safe; you do not need to delete anything"
	rescueSentence = "We added 1 GB to its disk, once and free of charge, so that you have room to delete data. " +
		"Your plan is not bigger: the extra room is not for more data"
	// memoryRestartHold is how long that alert stays open after the last such restart.
	memoryRestartHold = 30 * time.Minute
	// usageMailAfter is how long a CPU or memory alert must have been open before its owners are mailed.
	usageMailAfter     = 15 * time.Minute
	dailyClaimPrefix   = "daily:"
	outOfMemoryMessage = "Your database restarted because it ran out of memory"
	oomReason          = "OOMKilled"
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
		return noticeKind{tag: "database-read-only", closeWhenDeleted: true}
	case strings.HasPrefix(metric, uploadsMetric):
		return noticeKind{tag: "database-disk"}
	case metric == connectionsMetric:
		return noticeKind{tag: "database-connections", sampled: true}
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
	return metric == readOnlyMetric || metric == readOnlyUploadsMetric || metric == readOnlyRescuedMetric || metric == readOnlyPaidMetric
}

// ReadOnly keeps the project's read-only warning in step with the hold: one alert, so one mail, for as
// long as the database is held.
func (n *CustomerDiskNotices) ReadOnly(ctx context.Context, inst *domain.DatabaseInstance, held, uploads bool) {
	readCtx, cancel := context.WithTimeout(ctx, diskReadBudget)
	open, err := n.alerts.OpenForProject(readCtx, inst.ProjectID)
	cancel()
	if err != nil {
		log.Printf("customer disk notice: project %s: read its open alerts: %v", inst.ProjectID, err)
		return
	}
	metric, message := readOnlyKind(inst, uploads)
	for _, other := range []string{readOnlyMetric, readOnlyRescuedMetric, readOnlyUploadsMetric, readOnlyPaidMetric} {
		// The kind a hold started as stays its kind, so that one hold is one mail.
		if other != metric && held && findAlert(open, other) != nil {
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

// readOnlyKind is which warning a hold raises. The project's recorded disk says whether it was given the
// extra gigabyte.
func readOnlyKind(inst *domain.DatabaseInstance, uploads bool) (metric, message string) {
	switch {
	case uploads:
		return readOnlyUploadsMetric, readOnlyUploadsReason
	case rescued(inst):
		return readOnlyRescuedMetric, readOnlyMessage + ". " + rescueSentence
	case inst.Tier != domain.Free:
		return readOnlyPaidMetric, readOnlyMessage
	}
	return readOnlyMetric, readOnlyMessage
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
	return fmt.Sprintf("%s%s/%s/%s", dailyClaimPrefix, alert.Metric, alert.ProjectID, n.now().UTC().Format(time.DateOnly))
}

func noticeSubject(inst *domain.DatabaseInstance, alert domain.Alert, still bool) string {
	name := cleanName(inst.ProjectName)
	switch alert.Metric {
	case readOnlyMetric, readOnlyUploadsMetric, readOnlyRescuedMetric, readOnlyPaidMetric:
		return fmt.Sprintf("Your database %q is now read-only", name)
	case connectionsMetric:
		return fmt.Sprintf("Your database %q is using over 90%% of its connections", name)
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
	onceAtTheLevel     = "We send each of these once when the level is crossed, not on every check."
	oneADay            = "We send at most one of these a day for each database, not on every check."
	readOnlyStillWorks = "What still works\nReading your data, exporting it and signing in to your application. " +
		"Writing is refused until there is room again.\n\n"
	readOnlyAdvice      = readOnlyStillWorks + "What to do\nFree space, or move the database to a plan with a bigger disk. " + readOnlyHowToDelete
	readOnlyPaidAdvice  = readOnlyStillWorks + "What to do\nGrow the disk of this database in the Studio, or free space. " + readOnlyHowToDelete
	readOnlyHowToDelete = "To delete data, start your SQL in the Studio SQL editor with\n  SET TRANSACTION READ WRITE;\n" +
		"or run this in your own database client first\n  SET default_transaction_read_only = off;\n" +
		"DROP and TRUNCATE give the space back at once. After DELETE, run VACUUM FULL on the table from your own client. " +
		"The database takes writes again by itself once there is room.\n"
	readOnlyUploadsAdvice = readOnlyStillWorks + "What to do\nNothing. This is a problem on our side: we have been told and are " +
		"working on it. You do not need to delete anything.\n"
	onceForThisHold = "We send this once, not on every check."
	diskAdvice      = "What to do\nDelete data you no longer need, or move the database to a plan with a bigger disk. " +
		"Deleting only helps while the database is running: on a full disk it stops.\n"
)

func noticeText(alert domain.Alert) noticeWords {
	value := func(format string) string {
		if alert.Value == nil {
			return ""
		}
		return fmt.Sprintf(format, *alert.Value)
	}
	switch alert.Metric {
	case readOnlyMetric:
		return noticeWords{advice: readOnlyAdvice, footer: onceForThisHold}
	case readOnlyPaidMetric:
		return noticeWords{advice: readOnlyPaidAdvice, footer: onceForThisHold}
	case readOnlyRescuedMetric:
		return noticeWords{advice: rescueSentence + ".\n\n" + readOnlyAdvice, footer: onceForThisHold}
	case readOnlyUploadsMetric:
		return noticeWords{advice: readOnlyUploadsAdvice, footer: onceForThisHold}
	case connectionsMetric:
		return noticeWords{
			now: "The database has " + value("%.0f%%") + " of its connections in use now.",
			advice: "What to do\nClose connections you no longer use, share a few through a connection pool in your application, " +
				"or move the database to a plan that allows more connections. At 100% new connections are refused.\n",
			footer: onceAtTheLevel,
		}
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
			advice: "Connections that were open were dropped, so your application has to connect again.\n\n" +
				"What to do\nLook for heavy queries and for many open connections, or move the database to a bigger size.\n",
			footer: "We send one of these when it happens, not for every restart that follows within half an hour.",
		}
	}
	// The line the customer knows (80 or 90), not the reading that crossed it: a reading of 81 under an alert named 80 reads as a mistake.
	diskNow := ""
	if alert.Threshold != nil {
		diskNow = fmt.Sprintf("The disk is over %.0f%% full now.", *alert.Threshold)
	}
	return noticeWords{now: diskNow, advice: diskAdvice, footer: onceAtTheLevel}
}

// DatabaseRestartSource reads how a project's database containers have been running.
type DatabaseRestartSource interface {
	DatabaseContainerStates(ctx context.Context, namespace string) ([]k8s.ContainerCrash, error)
}

// SetRestartSource makes every sample also read whether the project's database was killed for lack of memory.
func (s *MetricsService) SetRestartSource(source DatabaseRestartSource) { s.restarts = source }

func (s *MetricsService) tellCustomerOfRestart(ctx context.Context, inst *domain.DatabaseInstance) {
	if s.diskNotices == nil || s.restarts == nil || inst.Namespace == "" || inst.DeploymentMode == domain.ModeDocker {
		return
	}
	states, err := s.restarts.DatabaseContainerStates(ctx, inst.Namespace)
	if err != nil {
		log.Printf("metrics sampler: read the database containers of %s: %v", inst.ProjectID, err)
		return
	}
	s.diskNotices.MemoryRestarts(ctx, inst, states)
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
