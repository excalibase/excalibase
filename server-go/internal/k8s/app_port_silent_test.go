package k8s

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const (
	refusedReadiness = "Readiness probe failed: dial tcp 10.42.0.7:8080: connect: connection refused"
	refusedStartup   = "Startup probe failed: dial tcp 10.42.0.7:8080: connect: connection refused"
	refusedHealth    = `Readiness probe failed: Get "http://10.42.0.7:8080/healthz": dial tcp 10.42.0.7:8080: connect: connection refused`
	slowReadiness    = "Readiness probe failed: dial tcp 10.42.0.7:8080: i/o timeout"
	unwell           = "Readiness probe failed: HTTP probe failed with statuscode: 503"
)

func portProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler:        corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt(8080)}},
		InitialDelaySeconds: 5, PeriodSeconds: 10, TimeoutSeconds: 3, FailureThreshold: 3,
	}
}

// portWait is a rollout whose one container starts now, and what its wait told of the port.
type portWait struct {
	t     *testing.T
	c     *Client
	start time.Time
	told  []toldPort
}

type toldPort struct {
	port  int32
	after time.Duration
}

func newPortWait(t *testing.T, probe *corev1.Probe) *portWait {
	t.Helper()
	w := &portWait{t: t, c: seedRollingPod(t, corev1.PodStatus{}), start: time.Now()}
	w.pod(func(pod *corev1.Pod) {
		running := probingPod(w.start, probe)
		pod.Spec, pod.Status = running.Spec, running.Status
	})
	return w
}

func (w *portWait) pod(change func(*corev1.Pod)) {
	w.t.Helper()
	pods := w.c.clientset.CoreV1().Pods(testNamespace)
	pod, err := pods.Get(context.Background(), "app-web-abc", metav1.GetOptions{})
	if err != nil {
		w.t.Fatal(err)
	}
	change(pod)
	if _, err := pods.Update(context.Background(), pod, metav1.UpdateOptions{}); err != nil {
		w.t.Fatal(err)
	}
}

// fails records a failed check of the container, seen first and last at the given times after its start.
func (w *portWait) fails(name, message string, first, last time.Duration) {
	w.t.Helper()
	event := unhealthyEvent(message, 3, w.start.Add(last))
	event.Name, event.FirstTimestamp = name, metav1.NewTime(w.start.Add(first))
	if _, err := w.c.clientset.CoreV1().Events(testNamespace).Create(context.Background(), &event, metav1.CreateOptions{}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *portWait) wait(imagePorts ...int32) error {
	ctx := OnPortSilent(context.Background(), imagePorts, func(port int32, _ []int32) {
		w.told = append(w.told, toldPort{port, time.Since(w.start)})
	})
	return w.c.WaitForAppRollout(ctx, testNamespace, "app-web", testDeployID, 10*time.Minute)
}

func (w *portWait) ports() []int32 {
	var ports []int32
	for _, told := range w.told {
		ports = append(ports, told.port)
	}
	return ports
}

// EXC-1593: an app that runs and listens on another port was "deploying" for ten minutes, and nothing named the port.
func TestWaitForAppRollout_TellsThatNothingAnswersOnThePort(t *testing.T) {
	for name, tt := range map[string]silentCase{
		"the image names another port": {message: refusedReadiness, imagePorts: []int32{80}, notBefore: 45 * time.Second, within: time.Minute},
		"an app with a disk":           {message: refusedStartup, imagePorts: []int32{80}, startup: true, notBefore: 45 * time.Second, within: time.Minute},
		"the image names this port":    {message: refusedReadiness, imagePorts: []int32{80, 8080}, notBefore: 2 * time.Minute, within: 135 * time.Second},
		"the image names none":         {message: refusedReadiness, notBefore: 2 * time.Minute, within: 135 * time.Second},
	} {
		t.Run(name, func(t *testing.T) { synctest.Test(t, tt.check) })
	}
}

type silentCase struct {
	message    string
	imagePorts []int32
	startup    bool
	within     time.Duration
	notBefore  time.Duration
}

func (tt silentCase) check(t *testing.T) {
	w := newPortWait(t, portProbe())
	if tt.startup {
		disk := portProbe()
		disk.InitialDelaySeconds, disk.PeriodSeconds = 0, 2
		w.pod(func(pod *corev1.Pod) {
			pod.Spec.Containers[0].ReadinessProbe, pod.Spec.Containers[0].StartupProbe = disk, portProbe()
		})
	}
	w.fails("a", tt.message, 5*time.Second, 25*time.Second) // the kubelet records no more for minutes
	err := w.wait(tt.imagePorts...)
	if !slices.Equal(w.ports(), []int32{8080}) || w.told[0].after < tt.notBefore || w.told[0].after > tt.within {
		t.Fatalf("told %v, want port 8080 once between %s and %s", w.told, tt.notBefore, tt.within)
	}
	var silent *PortSilentError
	if !errors.Is(err, ErrAppRollout) || !errors.As(err, &silent) || silent.Port != 8080 || !slices.Equal(silent.ImagePorts, tt.imagePorts) {
		t.Errorf("err = %v, want it to name the port", err)
	}
	if took := time.Since(w.start); took < 10*time.Minute {
		t.Errorf("the wait ended after %s; the notice must not end it", took)
	}
}

// What the client's own rate limiter says shortly before the deadline; it ended a deploy with "contact support".
const limiterRefusal = "client rate limiter Wait returned an error: rate: Wait(n=1) would exceed context deadline"

func TestWaitForAppRollout_TheLimiterJustBeforeTheDeadlineIsTheDeadline(t *testing.T) {
	for name, refused := range map[string]bool{"the port is refused": true, "nothing is known of the port": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newPortWait(t, portProbe())
				if refused {
					w.fails("a", refusedReadiness, 5*time.Second, 25*time.Second)
				}
				limitLate(w.c, "deployments", w.start.Add(10*time.Minute-3*time.Second))
				err := w.wait(80)
				if took := time.Since(w.start); took >= 10*time.Minute {
					t.Fatalf("ended after %s: the limiter was never met", took)
				}
				var silent *PortSilentError
				if !errors.Is(err, ErrAppRollout) || errors.As(err, &silent) != refused {
					t.Errorf("err = %v, want what the deadline says", err)
				}
			})
		})
	}
}

// limitLate has the client refuse every read of resource from a moment on, as its limiter does.
func limitLate(c *Client, resource string, from time.Time) {
	c.clientset.(*fake.Clientset).PrependReactor("*", resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		if time.Now().Before(from) {
			return false, nil, nil
		}
		return true, nil, errors.New(limiterRefusal)
	})
}

// A caller whose own time ends first is not told that the rollout failed.
func TestWaitForAppRollout_TheLimiterBeforeTheCallersDeadlineStaysAsItIs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newPortWait(t, portProbe())
		limitLate(w.c, "deployments", w.start)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := w.c.WaitForAppRollout(ctx, testNamespace, "app-web", testDeployID, 10*time.Minute); err == nil || errors.Is(err, ErrAppRollout) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestStopAndPreDeploy_TheLimiterJustBeforeTheDeadlineIsTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		c := seedRollingPod(t, corev1.PodStatus{})
		limitLate(c, "replicasets", start.Add(57*time.Second))
		err := c.waitForReplicaSetsGone(context.Background(), testNamespace, "", time.Minute)
		if !errors.Is(err, ErrAppPodsRemain) || time.Since(start) >= time.Minute {
			t.Errorf("stop: err = %v after %s", err, time.Since(start))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		c := newFakeClient()
		workload := renderPreDeploy(t, preDeployApp())
		limitLate(c, "jobs", start.Add(30*time.Second+preDeployGrace-3*time.Second))
		result, err := c.RunPreDeploy(context.Background(), testNamespace, startedNow(c.clientset.(*fake.Clientset), workload), 30*time.Second)
		if err != nil || !result.TimedOut || time.Since(start) < 30*time.Second || time.Since(start) >= 30*time.Second+preDeployGrace {
			t.Errorf("pre-deploy: %+v, %v after %s", result, err, time.Since(start))
		}
	})
}

// A slow app is never called wrong, and a notice that was given is taken back.
func TestWaitForAppRollout_TakesThePortNoticeBack(t *testing.T) {
	for name, then := range map[string]func(w *portWait){
		"another copy answers": func(w *portWait) {
			w.pod(func(pod *corev1.Pod) { pod.Status.ContainerStatuses[0].Ready = true })
		},
		"it answers with an error": func(w *portWait) { w.fails("b", unwell, 90*time.Second, 90*time.Second) },
		"it answers too slowly":    func(w *portWait) { w.fails("b", slowReadiness, 90*time.Second, 90*time.Second) },
		"the container restarts": func(w *portWait) {
			w.pod(func(pod *corev1.Pod) { pod.Status.ContainerStatuses[0].State.Running.StartedAt = metav1.Now() })
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newPortWait(t, portProbe())
				w.fails("a", refusedReadiness, 5*time.Second, 65*time.Second)
				time.AfterFunc(91*time.Second, func() { then(w) })
				err := w.wait(80)
				if !slices.Equal(w.ports(), []int32{8080, 0}) {
					t.Errorf("told %v, want the notice and then its end", w.told)
				}
				var silent *PortSilentError
				if errors.As(err, &silent) {
					t.Errorf("err = %v blames the port", err)
				}
			})
		})
	}
}

func TestWaitForAppRollout_DoesNotBlameThePort(t *testing.T) {
	for name, seed := range map[string]func(w *portWait){
		"no event":           func(*portWait) { /* none */ },
		"a timeout":          func(w *portWait) { w.fails("a", slowReadiness, 5*time.Second, 9*time.Minute) },
		"an error over HTTP": func(w *portWait) { w.fails("a", unwell, 5*time.Second, 9*time.Minute) },
		"refused, then an error": func(w *portWait) {
			w.fails("a", refusedReadiness, 5*time.Second, 25*time.Second)
			w.fails("b", unwell, 35*time.Second, 40*time.Second)
		},
		"an earlier run": func(w *portWait) {
			w.fails("a", refusedReadiness, -3*time.Minute, -time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := newPortWait(t, portProbe())
				seed(w)
				if err := w.wait(80); err == nil || strings.Contains(err.Error(), "8080") || len(w.told) != 0 {
					t.Errorf("told %v, err = %v", w.told, err)
				}
			})
		})
	}
}

// The kubelet drops most events of a pod that fails for long, so an old refusal says little of a check that can also
// be answered with an error.
func TestWaitForAppRollout_AnOldRefusalOfAHealthPathIsNotTheReason(t *testing.T) {
	for last, blamed := range map[time.Duration]bool{25 * time.Second: false, 5 * time.Minute: true} {
		synctest.Test(t, func(t *testing.T) {
			w := newPortWait(t, httpProbe("/healthz"))
			w.fails("a", refusedHealth, 5*time.Second, last)
			var silent *PortSilentError
			if err := w.wait(80); errors.As(err, &silent) != blamed {
				t.Errorf("last refused after %s: %v", last, err)
			}
		})
	}
}

// The client's rate is shared by every wait of the server.
func TestWaitForAppRollout_ReadsThePortsEventsSeldom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newPortWait(t, portProbe())
		w.fails("a", refusedReadiness, 5*time.Second, 25*time.Second)
		_ = w.wait(80)
		reads := 0
		for _, action := range w.c.clientset.(*fake.Clientset).Actions() {
			if action.Matches("list", "events") {
				reads++
			}
		}
		if reads == 0 || reads > 56 {
			t.Errorf("%d reads of events in ten minutes, want at most one in ten seconds after the first 45", reads)
		}
	})
}
