package handler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func TestRuntimeFailureReason(t *testing.T) {
	wrapped := func(cause error) error { return fmt.Errorf("%w: %w", edgefn.ErrRuntimeTransport, cause) }
	for want, err := range map[string]error{
		"connection reset":   wrapped(syscall.ECONNRESET),
		"connection refused": wrapped(syscall.ECONNREFUSED),
		"EOF":                wrapped(io.ErrUnexpectedEOF),
		"timeout":            wrapped(context.DeadlineExceeded),
		"caller gave up":     wrapped(context.Canceled),
		"other":              errors.New("something else"),
	} {
		if got := runtimeFailureReason(err); got != want {
			t.Errorf("reason of %v = %q, want %q", err, got, want)
		}
	}
}

// clusterWithRuntimePods names the runtime's pods.
type clusterWithRuntimePods struct{ *k8s.MockClient }

func (clusterWithRuntimePods) DenoRuntimePods(context.Context, string) ([]string, error) {
	return []string{"deno-runtime-new ready", "deno-runtime-old ready stopping"}, nil
}

// EXC-1290: a call that fails says in the log why, for which project, and which pods there were.
func TestAFailedCallLogsTheReasonTheProjectAndThePods(t *testing.T) {
	f := setupRestartHandler(t)
	f.runtime.start(t)
	if w := doJSON(f.router, http.MethodPost, testRestartBase+"/", restartFnBody("hello")); w.Code != http.StatusCreated {
		t.Fatalf("deploy: %d %s", w.Code, w.Body.String())
	}
	f.handler.k8sClient = clusterWithRuntimePods{f.k8s}
	f.handler.runtimeWait.retry = 0
	f.runtime.stop()
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	if code := invokeHello(f); code == http.StatusOK {
		t.Fatal("the stopped runtime answered")
	}
	for _, want := range []string{"function call failed: connection refused", testRestartProject, "deno-runtime-old ready stopping"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("log lacks %q:\n%s", want, logged.String())
		}
	}
}
