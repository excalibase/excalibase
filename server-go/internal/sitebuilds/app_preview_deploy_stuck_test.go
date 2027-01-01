package sitebuilds

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apppreviews"
)

// finishedLongAgo moves every finished build back past a one hour wait, or only just inside it.
func finishedLongAgo(bed *testBed, age time.Duration) {
	bed.dispatcher.options.PreviewDeployWait = time.Hour
	at := time.Now().Add(-age)
	bed.store.mu.Lock()
	defer bed.store.mu.Unlock()
	for _, build := range bed.store.builds {
		build.FinishedAt = &at
	}
}

// A deploy nobody can read, or one that was replaced, ends nothing by itself: past the deadline the preview fails, so it
// is not waited on forever, and before it the preview is left to whoever is still working on it.
func TestResume_ADeployThatCannotBeReadOrWasReplacedFailsTheTimedOutPreview(t *testing.T) {
	cases := map[string]*fakeDeploys{
		"deploy gone": {err: apphost.ErrDeployNotFound},
		"app gone":    {err: apphost.ErrAppNotFound},
		"replaced":    {statuses: []string{apphost.DeployStatusSuperseded}},
		"paused":      {statuses: []string{apphost.DeployStatusAborted}},
	}
	for name, deploys := range cases {
		t.Run(name+" before the deadline", func(t *testing.T) {
			bed, previews := restartedBed(t, deploys)
			finishedLongAgo(bed, time.Minute)
			bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
			if len(previews.failed) != 0 || len(previews.ready) != 0 {
				t.Fatalf("ready %v failed %v", previews.ready, previews.failed)
			}
		})
		t.Run(name+" past the deadline", func(t *testing.T) {
			bed, previews := restartedBed(t, deploys)
			finishedLongAgo(bed, 2*time.Hour)
			bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
			if previews.failed["pv-id-1"] == "" || len(previews.ready) != 0 {
				t.Fatalf("ready %v failed %v", previews.ready, previews.failed)
			}
			if statuses := bed.provider.postedStatuses(); len(statuses) != 1 {
				t.Fatalf("statuses = %+v", statuses)
			}
		})
	}
}

// A build that finished without a deploy id has nothing to wait on: the preview fails at once, it is not skipped.
func TestResume_ABuildWithNoDeployFailsItsPreviewAtOnce(t *testing.T) {
	deploys := &fakeDeploys{statuses: []string{apphost.DeployStatusRolling}}
	bed, previews := restartedBed(t, deploys)
	bed.store.mu.Lock()
	for _, build := range bed.store.builds {
		build.DeployID = ""
	}
	bed.store.mu.Unlock()
	reads := deploys.readCount()
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	if previews.failed["pv-id-1"] == "" || len(previews.ready) != 0 {
		t.Fatalf("ready %v failed %v", previews.ready, previews.failed)
	}
	if deploys.readCount() != reads {
		t.Fatal("a deploy that does not exist was read")
	}
}

// A preview removed or closed while its deploy failed gets no failed status on the commit.
func TestResume_AFailedDeployOfAPreviewThatIsGoneSaysNothing(t *testing.T) {
	bed, previews := restartedBed(t, &fakeDeploys{statuses: []string{apphost.DeployStatusFailed}, reason: "boom"})
	previews.failBuildingErr = apppreviews.ErrNotFound
	bed.dispatcher.ResumePreviewDeploys(context.Background(), 0)
	if statuses := bed.provider.postedStatuses(); len(statuses) != 0 {
		t.Fatalf("statuses = %+v", statuses)
	}
}
