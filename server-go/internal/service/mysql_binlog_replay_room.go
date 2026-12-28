package service

import (
	"context"
	"log"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A replay writes its own binary log on the volume it restores, and nothing wants it but that
// database's copies: it has no backup yet. A large one would fill the disk (EXC-1260), so what
// every copy has applied is removed while it runs.

const mysqlReplayPurgeEvery = 10 * time.Second

// keepReplayRoom removes the applied binlogs of the database being replayed into until stop, which
// removes them once more.
func (a *MySQLBackupAdapter) keepReplayRoom(ctx context.Context, inst *domain.DatabaseInstance,
	cluster *unstructured.Unstructured) (stop func()) {
	every := a.replayPurgeEvery
	if every == 0 {
		every = mysqlReplayPurgeEvery
	}
	running, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-running.Done():
				return
			case <-ticker.C:
				a.purgeApplied(running, inst, cluster)
			}
		}
	}()
	return func() {
		cancel()
		<-done
		a.purgeApplied(ctx, inst, cluster)
	}
}

// purgeApplied removes from every instance what all of them have applied. A failure only leaves the
// files where they are: the replay goes on.
func (a *MySQLBackupAdapter) purgeApplied(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) {
	ctx, cancel := context.WithTimeout(ctx, orDefault(a.replayExecLimit, mysqlReplayExecLimit))
	defer cancel()
	pods, executed, err := a.executedByEveryCopy(ctx, inst, cluster)
	for i := 0; err == nil && i < len(pods); i++ {
		err = a.purgePod(ctx, inst.Namespace, pods[i], executed)
	}
	if err != nil && ctx.Err() == nil {
		log.Printf("WARNING: restore of %s: remove the replayed binlogs: %v", inst.ProjectID, err)
	}
}
