package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// EXC-660: on a cluster the operator rewrites pg_hba later, no login is made until the server says the new lines are live.

func fenceAnswers(h *rotationHarness, answers ...string) *int {
	probes := 0
	previous := h.kube.ExecAnswer
	h.kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), readerFenceProbeTag) {
			answer := answers[min(probes, len(answers)-1)]
			probes++
			return answer, nil
		}
		return previous(cmd)
	}
	return &probes
}

func quickFencePolling(t *testing.T) {
	t.Helper()
	attempts, interval := readerFenceAttempts, readerFenceInterval
	readerFenceAttempts, readerFenceInterval = 3, time.Millisecond
	t.Cleanup(func() { readerFenceAttempts, readerFenceInterval = attempts, interval })
}

func TestPreviewDatabaseGrant_MakesNoLoginWhileTheServerHasNotLoadedTheFence(t *testing.T) {
	quickFencePolling(t)
	h, access := previewDatabaseHarness(t)
	probes := fenceAnswers(h, "false")
	_, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID)
	if !errors.Is(err, ErrReaderFenceNotLive) {
		t.Fatalf("Grant = %v", err)
	}
	if len(h.kube.ExecStdin) != 0 || *probes != 3 {
		t.Fatalf("role SQL ran %d times after %d probes", len(h.kube.ExecStdin), *probes)
	}
}

func TestPreviewDatabaseGrant_WaitsForTheFenceThenMakesTheLogin(t *testing.T) {
	quickFencePolling(t)
	h, access := previewDatabaseHarness(t)
	probes := fenceAnswers(h, "false", "false", "true")
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); err != nil {
		t.Fatalf("Grant: %v", err)
	}
	if *probes != 3 || !strings.Contains(strings.Join(h.kube.ExecStdin, "\n"), "CREATE ROLE") {
		t.Fatalf("probes %d, role SQL %v", *probes, h.kube.ExecStdin)
	}
}

func TestPreviewDatabaseGrant_AProbeThatFailsMakesNoLogin(t *testing.T) {
	quickFencePolling(t)
	h, access := previewDatabaseHarness(t)
	previous := h.kube.ExecAnswer
	h.kube.ExecAnswer = func(cmd []string) (string, error) {
		if strings.Contains(strings.Join(cmd, " "), readerFenceProbeTag) {
			return "", errors.New("exec refused")
		}
		return previous(cmd)
	}
	if _, err := access.Grant(context.Background(), rotProject, testPreviewDatabaseID); err == nil || len(h.kube.ExecStdin) != 0 {
		t.Fatalf("Grant = %v, SQL ran %d", err, len(h.kube.ExecStdin))
	}
}

func TestReaderFenceProbe_AsksForTheGroupRejectLineLoadedAfterTheFileWasWritten(t *testing.T) {
	sql := strings.Join(readerFenceProbeCommand("app"), " ")
	for _, want := range []string{"pg_hba_file_rules", "+excalibase_reader", "'reject'", "pg_conf_load_time()", "pg_stat_file"} {
		if !strings.Contains(sql, want) {
			t.Errorf("the probe lacks %s", want)
		}
	}
}
