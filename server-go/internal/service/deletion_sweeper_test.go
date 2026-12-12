package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type countingSweep struct{ deletions, purges int }

func (c *countingSweep) RunDueDeletions(context.Context) DeletionSweepReport {
	c.deletions++
	return DeletionSweepReport{Deleted: []string{"p"}}
}

func (c *countingSweep) PurgeDueRetainedBackups(context.Context) RetainedBackupSweepReport {
	c.purges++
	return RetainedBackupSweepReport{}
}

type neverLeader struct{}

func (neverLeader) Acquire(context.Context) (storage.LeaderLease, bool, error) {
	return nil, false, nil
}

func TestDeletionSweeperRunsBothSweepsWhenLeading(t *testing.T) {
	work := &countingSweep{}
	sweeper := NewDeletionSweeper(DeletionSweeperConfig{Work: work, Lock: AlwaysLeader{}})
	sweeper.tick(context.Background())
	if work.deletions != 1 || work.purges != 1 {
		t.Fatalf("deletions=%d purges=%d, want one of each", work.deletions, work.purges)
	}
}

func TestDeletionSweeperDoesNothingWithoutLeadership(t *testing.T) {
	work := &countingSweep{}
	sweeper := NewDeletionSweeper(DeletionSweeperConfig{Work: work, Lock: neverLeader{}})
	sweeper.tick(context.Background())
	if work.deletions+work.purges != 0 {
		t.Fatal("only the leading replica sweeps")
	}
}

func TestDeletionSweeperStartStop(t *testing.T) {
	sweeper := NewDeletionSweeper(DeletionSweeperConfig{Work: &countingSweep{}, Lock: AlwaysLeader{}})
	sweeper.Start(context.Background())
	sweeper.Start(context.Background())
	sweeper.Stop()
	sweeper.Stop()
}

type countingAccounts struct{ runs int }

func (c *countingAccounts) RunDue(context.Context) accountdelete.Report {
	c.runs++
	return accountdelete.Report{Purged: 1}
}

// EXC-989: a deleted account goes once its grace period is over, after its orgs' projects, in the same sweep.
func TestDeletionSweeperPurgesDueAccountsAfterProjects(t *testing.T) {
	accounts := &countingAccounts{}
	sweeper := NewDeletionSweeper(DeletionSweeperConfig{Work: &countingSweep{}, Accounts: accounts, Lock: AlwaysLeader{}})
	sweeper.tick(context.Background())
	if accounts.runs != 1 {
		t.Fatalf("account sweep ran %d times", accounts.runs)
	}
	NewDeletionSweeper(DeletionSweeperConfig{Work: &countingSweep{}, Accounts: accounts, Lock: neverLeader{}}).tick(context.Background())
	if accounts.runs != 1 {
		t.Fatal("a replica that does not lead swept accounts")
	}
}
