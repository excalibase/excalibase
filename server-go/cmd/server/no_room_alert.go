package main

import (
	"context"
	"log"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const (
	noRoomMetric = "platform.no_room:"
	// noRoomQuiet is the least time between two alerts for one size while the alert table cannot be read,
	// so that an open one cannot be seen. The admin mail itself goes at most once an hour.
	noRoomQuiet   = time.Hour
	noRoomTimeout = 10 * time.Second // for the read of the open alerts, and again for the save
)

// watchNoRoom alerts staff when a customer is refused for lack of room (EXC-1376).
func watchNoRoom(provSvc *service.ProvisioningService, alerts *service.AlertingService, notifier service.AlertNotifier) {
	provSvc.OnNoRoom(newNoRoomAlerts(alerts, notifier).report)
}

// noRoomAlerts keeps one platform alert open per thing asked for that there is no room for.
type noRoomAlerts struct {
	alerts   *service.AlertingService
	notifier service.AlertNotifier
	now      func() time.Time
	mu       sync.Mutex // one read and write of the alert table at a time
	raisedAt map[string]time.Time

	queue   sync.Mutex
	pending map[string]bool // the last word on each size not yet handled: refused or admitted
	working bool
}

func newNoRoomAlerts(alerts *service.AlertingService, notifier service.AlertNotifier) *noRoomAlerts {
	return &noRoomAlerts{alerts: alerts, notifier: notifier, now: time.Now, raisedAt: map[string]time.Time{},
		pending: map[string]bool{}}
}

// report does not hold the request that was refused or admitted: the alert table and the mail can hang.
// One worker handles what is waiting, so a hung table holds one goroutine and not one per request.
func (a *noRoomAlerts) report(asked string, refused bool) {
	a.queue.Lock()
	defer a.queue.Unlock()
	a.pending[asked] = refused
	if !a.working {
		a.working = true
		go a.drain()
	}
}

func (a *noRoomAlerts) drain() {
	for asked, refused, more := a.next(); more; asked, refused, more = a.next() {
		a.change(asked, refused)
	}
}

func (a *noRoomAlerts) next() (asked string, refused, more bool) {
	a.queue.Lock()
	defer a.queue.Unlock()
	for asked, refused = range a.pending {
		delete(a.pending, asked)
		return asked, refused, true
	}
	a.working = false
	return "", false, false
}

func (a *noRoomAlerts) change(asked string, refused bool) {
	change := a.track(asked, refused)
	if a.notifier != nil && (change.Raised != nil || change.Resolved != nil) {
		a.notifier.Notify(context.Background(), change)
	}
}

func (a *noRoomAlerts) track(asked string, refused bool) service.AlertChange {
	a.mu.Lock()
	defer a.mu.Unlock()
	metric := noRoomMetric + asked
	ctx, cancel := context.WithTimeout(context.Background(), noRoomTimeout)
	defer cancel()
	open, err := a.alerts.OpenForProject(ctx, "")
	if err != nil {
		log.Printf("WARN: no room for %s: %v", asked, err)
	}
	build := func() domain.Alert {
		return domain.Alert{
			ID: metric + "-" + strconv.FormatInt(a.now().UnixNano(), 10), Severity: severityCritical,
			Message: "A customer was refused: there is no room for " + asked + ". The server log says what ran short",
		}
	}
	isOpen := slices.ContainsFunc(open, func(alert domain.Alert) bool { return alert.Metric == metric })
	if refused == isOpen || (refused && err != nil && a.now().Sub(a.raisedAt[metric]) < noRoomQuiet) {
		return service.AlertChange{}
	}
	if refused {
		a.raisedAt[metric] = a.now()
	}
	saving, stop := context.WithTimeout(context.Background(), noRoomTimeout)
	defer stop()
	return a.alerts.TrackAmongWithin(saving, open, "", metric, refused, build)
}
