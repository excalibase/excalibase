//go:build integration

package dockerapps

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const diskGapRuns = 5

// EXC-917: the gap a deploy of an app with a disk leaves on a single host, measured by a request loop that runs in the
// edge's container and asks the app by its name on the project network, with the prepared switch off and on.
// Set LIVE_DISK_GAP=1 to run it; it is a measurement, not a check.
//
// Run: LIVE_DISK_GAP=1 go test -tags=integration ./internal/dockerapps/ -run TestRealEngineDiskDeployGap -v -count=1 -timeout 30m
func TestRealEngineDiskDeployGap(t *testing.T) {
	if os.Getenv("LIVE_DISK_GAP") == "" {
		t.Skip("set LIVE_DISK_GAP=1 to measure the gap")
	}
	cold := os.Getenv("LIVE_DISK_GAP") == "cold"
	for _, prepared := range []bool{false, true} {
		name := map[bool]string{false: "off", true: "on"}[prepared]
		t.Run("prepared switch "+name, func(t *testing.T) {
			gaps := measureSingleHostGaps(t, prepared, cold)
			slices.Sort(gaps)
			t.Logf("RESULT singlehost cold=%v prepared=%s gaps(ms) sorted=%v p50=%d max=%d", cold, name, gaps, gaps[len(gaps)/2], gaps[len(gaps)-1])
		})
	}
}

// gapImages are the images the deploys alternate between. A cold deploy runs an image the engine does not hold yet,
// so the pull is part of the switch: the two tags are ones only this test pulls, removed after the rig is gone.
func gapImages(t *testing.T, cold bool) []string {
	t.Helper()
	if !cold {
		return []string{itBusybox, itBusybox}
	}
	// Two tags nothing else on the engine uses, named by whoever measures, since the test removes them afterwards.
	images := strings.Fields(os.Getenv("LIVE_DISK_GAP_COLD_IMAGES"))
	if len(images) != 2 {
		t.Skip("set LIVE_DISK_GAP_COLD_IMAGES to two image tags the engine does not have, to measure a deploy that pulls")
	}
	for _, image := range images {
		if exec.Command("docker", "image", "inspect", image).Run() == nil {
			t.Skipf("%s is already on the engine, so it is not this test's to remove", image)
		}
	}
	// Registered before the rig, so it runs after the rig has removed the containers that use the images.
	t.Cleanup(func() {
		for _, image := range images {
			_ = exec.Command("docker", "rmi", image).Run()
		}
	})
	return images
}

func measureSingleHostGaps(t *testing.T, prepared, cold bool) []int64 {
	t.Helper()
	images := gapImages(t, cold)
	rig := newRealRig(t)
	versioned := func(run int) *apphost.App {
		app := rig.itApp(fmt.Sprintf("v%d", run))
		app.Image = images[run%2]
		return app
	}
	var gaps []int64
	rig.deployDisk(versioned(0), "dep-0", prepared)
	for run := 1; run <= diskGapRuns; run++ {
		stop := rig.startLoop()
		time.Sleep(2 * time.Second)
		rig.deployDisk(versioned(run), fmt.Sprintf("dep-%d", run), prepared)
		time.Sleep(3 * time.Second)
		gap, failed, total := stop()
		t.Logf("run %d: gap %d ms, %d of %d requests failed", run, gap.Milliseconds(), failed, total)
		gaps = append(gaps, gap.Milliseconds())
		if cold {
			_ = exec.Command("docker", "rmi", images[(run+1)%2]).Run()
		}
	}
	return gaps
}

// deployDisk is realRig.deploy with the prepared switch chosen, as the service sets it on the workload.
func (r *realRig) deployDisk(app *apphost.App, deployID string, prepared bool) {
	r.t.Helper()
	opts := RenderOptions("apps.example.com", "default")
	opts.DeployID, opts.EnvRevision = deployID, "1"
	workload, err := k8s.RenderAppWorkload(r.db, app, stubResolver{}, opts)
	if err != nil {
		r.t.Fatal(err)
	}
	workload.PreparedSwitch = prepared
	ctx := context.Background()
	if err := r.rt.CreateAppDisk(ctx, r.db, app, "", k8s.DiskJobOptions{Timeout: time.Minute}); err != nil {
		r.t.Fatalf("disk for %s: %v", deployID, err)
	}
	if err := r.rt.ApplyAppWorkload(ctx, r.db, workload); err != nil {
		r.t.Fatalf("apply %s: %v", deployID, err)
	}
	if err := r.rt.WaitForAppRollout(ctx, r.db, k8s.AppObjectName(app.Name), deployID, 2*time.Minute); err != nil {
		r.t.Fatalf("rollout %s: %v", deployID, err)
	}
}

// startLoop runs a request loop in the edge's container: one request after another to the app's name on the project
// network, each line the machine's uptime (10 ms steps) and whether it answered. The returned func stops it and
// answers the gap: from the first failure to the last, plus the length of one request.
func (r *realRig) startLoop() func() (time.Duration, int, int) {
	r.t.Helper()
	target := "http://web." + engineproxy.AppServiceDomain + ":8080/"
	script := `rm -f /tmp/stop /tmp/gap.log; while [ ! -f /tmp/stop ]; do t=$(cut -d" " -f1 /proc/uptime); ` +
		`if wget -qO- -T 1 ` + target + ` >/dev/null 2>&1; then echo "$t 1"; else echo "$t 0"; fi; done >/tmp/gap.log`
	if output, err := exec.Command("docker", "exec", "-d", r.edge, "sh", "-c", script).CombinedOutput(); err != nil {
		r.t.Fatalf("start the loop: %v\n%s", err, output)
	}
	return func() (time.Duration, int, int) {
		_ = exec.Command("docker", "exec", r.edge, "touch", "/tmp/stop").Run()
		time.Sleep(1500 * time.Millisecond)
		output, err := exec.Command("docker", "exec", r.edge, "cat", "/tmp/gap.log").Output()
		if err != nil {
			r.t.Fatalf("read the loop: %v", err)
		}
		return loopGap(string(output))
	}
}

type loopSample struct {
	at       float64
	answered bool
}

// parseLoop reads "<uptime> <1|0>" lines and skips the ones it cannot read.
func parseLoop(log string) []loopSample {
	var samples []loopSample
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		at, err := strconv.ParseFloat(fields[0], 64)
		if err != nil {
			continue
		}
		samples = append(samples, loopSample{at: at, answered: fields[1] == "1"})
	}
	return samples
}

// loopGap is the time between the first failed request and the last, plus one step; a loop with none has no gap.
func loopGap(log string) (time.Duration, int, int) {
	samples := parseLoop(log)
	var failed int
	var first, last, step float64
	for i, sample := range samples {
		if i > 0 && sample.at > samples[i-1].at && (step == 0 || sample.at-samples[i-1].at < step) {
			step = sample.at - samples[i-1].at
		}
		if sample.answered {
			continue
		}
		if failed == 0 {
			first = sample.at
		}
		failed++
		last = sample.at
	}
	if failed == 0 {
		return 0, 0, len(samples)
	}
	return time.Duration((last - first + step) * float64(time.Second)), failed, len(samples)
}

func TestLoopGap_IsFromTheFirstFailureToTheLastPlusOneStep(t *testing.T) {
	log := "10.00 1\n10.01 1\n10.02 0\n10.03 0\n10.06 0\n10.07 1\n"
	gap, failed, total := loopGap(log)
	if gap != 50*time.Millisecond || failed != 3 || total != 6 {
		t.Fatalf("gap %v, %d failed of %d: want 50ms (10.02 to 10.06 plus a 10 ms step), 3 of 6", gap, failed, total)
	}
	if gap, failed, total := loopGap("10.00 1\n10.01 1\n"); gap != 0 || failed != 0 || total != 2 {
		t.Fatalf("a loop with no failure has no gap: %v %d %d", gap, failed, total)
	}
	if gap, _, total := loopGap("garbage\n\n10.00 1\n"); gap != 0 || total != 1 {
		t.Fatalf("unreadable lines are skipped: %v %d", gap, total)
	}
}
