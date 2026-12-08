//go:build live

package service

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	blueGreenLiveInterval = 50 * time.Millisecond
	// The two versions are told apart by the Server header of two nginx releases the harness already pins.
	blueGreenV1      = "nginx/1.27"
	blueGreenV2      = "nginx/1.28"
	blueGreenSettle  = 8 * time.Second
	blueGreenStandby = 1
)

// EXC-918: a blue-green deploy and a switch back lose no request through the real edge.
//
// Run with: go test ./internal/service/ -tags=live -run TestLiveBlueGreenSwitchLosesNoRequest -v -count=1 -timeout 40m
func TestLiveBlueGreenSwitchLosesNoRequest(t *testing.T) {
	lab := startAppLiveLab(t)
	app := lab.app(t, "proj-livebg", "web", testimages.NginxUnprivileged127)
	app.DeployStrategy, app.StandbyMinutes = apphost.StrategyBlueGreen, blueGreenStandby
	svc, deploys, apps := lab.service(app)
	svc.SetFeatureFlags(features.NewStatic(features.AppBlueGreen))

	first := lab.deploy(t, svc, app)
	lab.expectOutcome(t, deploys, first.ID, apphost.DeployStatusSucceeded, apphost.StatusRunning)
	probe := newEdgeProbe(t, lab, app)
	eventuallyLive(t, "v1 answers through the edge", 3*time.Minute, func() bool { return probe.get().version == blueGreenV1 })

	apps.mu.Lock()
	apps.apps[app.ProjectID+"/"+app.ID].Image = testimages.NginxUnprivileged128
	apps.mu.Unlock()

	load := probe.startLoad()
	second := lab.deploy(t, svc, app)
	lab.expectOutcome(t, deploys, second.ID, apphost.DeployStatusSucceeded, apphost.StatusRunning)
	switched := deploys.getByID(second.ID)
	if strategy := switched.Spec.Report.Strategy; strategy == nil || strategy.Kind != apphost.StrategyBlueGreen || strategy.StandbyUntil == nil {
		t.Fatalf("the deploy did not run blue-green: %+v", switched.Spec.Report)
	}
	standbyUntil := *switched.Spec.Report.Strategy.StandbyUntil
	time.Sleep(blueGreenSettle)

	result, err := switchBackResult(svc, app, first.ID)
	if err != nil {
		t.Fatalf("switch back inside the window: %v", err)
	}
	t.Logf("switched back to %s as %s", first.ID, result.Deploy.ID)
	time.Sleep(blueGreenSettle)
	total, failures, answers := load.stop()

	t.Logf("%d requests through the edge across both switches, %d failed; answers in order: %v", total, len(failures), answers)
	if len(failures) > 0 {
		t.Errorf("dropped %d of %d requests; first: %s", len(failures), total, failures[0])
	}
	if want := []string{blueGreenV1, blueGreenV2, blueGreenV1}; !equalStrings(answers, want) {
		t.Errorf("answers moved %v, want %v", answers, want)
	}
	if minimum := int64(2 * blueGreenSettle / blueGreenLiveInterval / 2); total < minimum {
		t.Errorf("only %d requests were sent, want at least %d for the proof to mean anything", total, minimum)
	}

	t.Run("a switch after the window has ended is refused", func(t *testing.T) {
		expectExpiredSwitchRefused(t, svc, probe, app, second.ID, standbyUntil)
	})

	t.Run("a restarted platform retires the warm copies at the window end and no request fails", func(t *testing.T) {
		expectRestartedPlatformRetires(t, lab, probe, apps, deploys, app)
	})
}

func expectExpiredSwitchRefused(t *testing.T, svc *AppDeployService, probe *edgeProbe, app *apphost.App, target string, standbyUntil time.Time) {
	t.Helper()
	time.Sleep(time.Until(standbyUntil.Add(2 * time.Second)))
	_, err := switchBackResult(svc, app, target)
	if !errors.Is(err, ErrSwitchBackExpired) {
		t.Fatalf("want the expired window refused, got %v", err)
	}
	if got := probe.get(); got.err != nil || got.version != blueGreenV1 {
		t.Fatalf("the refused switch moved traffic: %+v", got)
	}
}

func expectRestartedPlatformRetires(t *testing.T, lab *appLiveLab, probe *edgeProbe, apps *fakeAppStoreForDeploy, deploys *fakeDeployStore, app *apphost.App) {
	t.Helper()
	if before := len(strings.Fields(lab.readyPods(t, app))); before != 2 {
		t.Fatalf("%d ready pods before the retire, want the serving copy and the warm one", before)
	}
	afterRestart := lab.newService(apps, deploys)
	afterRestart.SetFeatureFlags(features.NewStatic(features.AppBlueGreen))
	load := probe.startLoad()
	if retired := afterRestart.RetireExpiredStandbys(lab.ctx, time.Now()); retired != 1 {
		t.Fatalf("the restarted platform retired %d standbys, want 1", retired)
	}
	eventuallyLive(t, "only the serving copy is left", 3*time.Minute, func() bool { return len(strings.Fields(lab.readyPods(t, app))) == 1 })
	time.Sleep(blueGreenSettle)
	total, failures, answers := load.stop()
	t.Logf("%d requests across the retire, %d failed; answers: %v", total, len(failures), answers)
	if len(failures) > 0 {
		t.Errorf("the retire dropped %d of %d requests; first: %s", len(failures), total, failures[0])
	}
	if want := []string{blueGreenV1}; !equalStrings(answers, want) {
		t.Errorf("the retire moved traffic: %v, want only %v", answers, want)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// edgeProbe calls the app through the HAProxy edge, the way a visitor does.
type edgeProbe struct {
	client *http.Client
	url    string
	host   string
}

type edgeAnswer struct {
	version string
	err     error
}

func newEdgeProbe(t *testing.T, lab *appLiveLab, app *apphost.App) *edgeProbe {
	t.Helper()
	host, err := appLiveRoute.Public().Hostname(app.Name, app.ProjectID)
	if err != nil {
		t.Fatalf("hostname: %v", err)
	}
	return &edgeProbe{
		client: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}},
		url:    "http://" + net.JoinHostPort(lab.nodeIP, strconv.Itoa(appLiveNodePort)) + "/",
		host:   host,
	}
}

func (p *edgeProbe) get() edgeAnswer {
	request, err := http.NewRequestWithContext(context.Background(), http.MethodGet, p.url, nil)
	if err != nil {
		return edgeAnswer{err: err}
	}
	request.Host = p.host
	response, err := p.client.Do(request)
	if err != nil {
		return edgeAnswer{err: err}
	}
	defer response.Body.Close()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		return edgeAnswer{err: err}
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return edgeAnswer{err: errors.New("status " + strconv.Itoa(response.StatusCode))}
	}
	server := response.Header.Get("Server")
	for _, version := range []string{blueGreenV1, blueGreenV2} {
		if strings.HasPrefix(server, version) {
			return edgeAnswer{version: version}
		}
	}
	return edgeAnswer{err: errors.New("unknown Server header " + server)}
}

type edgeLoad struct {
	done chan struct{}
	wg   sync.WaitGroup
	mu   sync.Mutex
	// total, failures and the answers in the order the requests were sent, repeats collapsed.
	total    int64
	failures []string
	answers  []string
	last     string
}

// startLoad fires a request every blueGreenLiveInterval, each on its own goroutine so a slow one never lowers the rate.
func (p *edgeProbe) startLoad() *edgeLoad {
	load := &edgeLoad{done: make(chan struct{})}
	ticker := time.NewTicker(blueGreenLiveInterval)
	load.wg.Add(1)
	go func() {
		defer load.wg.Done()
		defer ticker.Stop()
		for {
			select {
			case <-load.done:
				return
			case at := <-ticker.C:
				load.wg.Add(1)
				go load.send(p, at)
			}
		}
	}()
	return load
}

func (l *edgeLoad) send(p *edgeProbe, at time.Time) {
	defer l.wg.Done()
	answer := p.get()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total++
	if answer.err != nil {
		l.failures = append(l.failures, at.Format(time.RFC3339Nano)+": "+answer.err.Error())
		return
	}
	if answer.version != l.last {
		l.last = answer.version
		l.answers = append(l.answers, answer.version)
	}
}

func (l *edgeLoad) stop() (int64, []string, []string) {
	close(l.done)
	l.wg.Wait()
	return l.total, l.failures, l.answers
}
