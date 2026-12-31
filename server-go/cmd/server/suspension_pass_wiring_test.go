package main

import (
	"os"
	"strings"
	"testing"
)

// The pass is of no use unless the sweep runs it, and after the credit hold it must respect is wired.
func TestTheSweepRunsTheSuspensionPassOnceCreditIsWired(t *testing.T) {
	body, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	credit := strings.Index(string(body), "startCreditZero(cfg, sqlStore, deps, pauseSvc)")
	sweep := strings.Index(string(body), "startAccountWork(sqlStore, deps.suspensions)")
	if credit < 0 || sweep < credit {
		t.Errorf("credit hold at %d, sweep with the pass at %d, want the sweep after", credit, sweep)
	}
}
