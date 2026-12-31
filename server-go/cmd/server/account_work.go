package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
)

// startAccountWork finishes suspensions and releases a server left half done, on every replica and whatever
// EXCALIBASE_DUE_WORK_ENABLED says. The stop does not wait: a row left behind is taken over when its lease ends.
func startAccountWork(store any, suspensions *adminconsole.SuspensionService) func() {
	due := dueWorkStoreOf(store)
	if due == nil || suspensions == nil {
		return func() {}
	}
	suspensions.UseQueue(due, dueWorkOwner())
	ctx, cancel := context.WithCancel(context.Background())
	go suspensions.RunQueue(ctx, dueWorkPoll)
	return cancel
}
