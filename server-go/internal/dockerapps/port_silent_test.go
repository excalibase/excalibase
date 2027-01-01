package dockerapps

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// fakeProbe is how the app's port answers in the fake engine.
type fakeProbe struct {
	// probeOK decides an exec of the probe; nil passes every probe.
	probeOK func(c *fakeContainer) bool
	// probeExit is the exit code of a probe that does not pass; 0 is 1.
	probeExit int
	// exposed is the EXPOSE list of the test image.
	exposed map[string]struct{}
}

// justStarted is the time of the container's latest start, when a test sets one.
type justStarted struct{ started time.Time }

func (s justStarted) or(usual string) string {
	if s.started.IsZero() {
		return usual
	}
	return s.started.Format(time.RFC3339Nano)
}

// EXC-1593: on a single host too, an app that runs and does not answer on its port is told so, with the image's ports.
func TestRollout_TellsThatNothingAnswersOnThePort(t *testing.T) {
	for name, tt := range map[string]struct {
		exit    int
		started time.Duration
		want    bool
	}{
		"refused for a minute":        {exit: probeRefused, started: time.Minute, want: true},
		"refused, but just started":   {exit: probeRefused, started: time.Second},
		"another answer or no answer": {exit: 1, started: time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.engine.exposed = map[string]struct{}{"80/tcp": {}}
			h.engine.probeOK, h.engine.probeExit = func(*fakeContainer) bool { return false }, tt.exit
			h.deploy(freeApp(), "dep-1")
			h.engine.appContainers("app-01")[0].started = time.Now().Add(-tt.started)
			var told []int32
			ctx := k8s.OnPortSilent(context.Background(), nil, func(port int32, imagePorts []int32) {
				if !slices.Equal(imagePorts, []int32{80}) {
					t.Errorf("the image's ports are %v", imagePorts)
				}
				told = append(told, port)
			})
			err := h.rt.WaitForAppRollout(ctx, testDB, "app-web", "dep-1", 50*time.Millisecond)
			var silent *k8s.PortSilentError
			if !errors.Is(err, k8s.ErrAppRollout) || errors.As(err, &silent) != tt.want || slices.Equal(told, []int32{8080}) != tt.want {
				t.Errorf("told %v, err = %v", told, err)
			}
		})
	}
}
