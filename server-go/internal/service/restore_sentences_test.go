package service

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The recovery pass tells a closed database from every other stopped project by
// the sentence on its row. Every sentence a restore can leave is listed here
// with what the pass does with it, so a new or changed one cannot fall through.

// What happens to a stopped project whose database the pass opens.
const (
	backInService   = "back in service"
	waitsOnCustomer = "waits for the customer"
	waitsOnStaff    = "waits for staff"
)

func restoreSentences() map[string]struct{ sentence, then string } {
	also := fmt.Sprintf(RestoreAlsoCopiedFormat, "b-2")
	return map[string]struct{ sentence, then string }{
		"RestoreWritesStillStopped":          {RestoreWritesStillStopped, backInService},
		"RestoreStoppedReason":               {RestoreStoppedReason, waitsOnCustomer},
		"RestoreFirewallDownFormat":          {fmt.Sprintf(RestoreFirewallDownFormat, "b-1"), waitsOnCustomer},
		"RestoreNotPutBackFormat":            {fmt.Sprintf(RestoreNotPutBackFormat, "b-1"), waitsOnCustomer},
		"RestoreHeldFormat":                  {fmt.Sprintf(RestoreHeldFormat, "b-1"), waitsOnCustomer},
		"RestoreAlsoCopiedFormat":            {RestoreStoppedReason + also, waitsOnCustomer},
		"InPlaceInterruptedReason":           {InPlaceInterruptedReason, waitsOnCustomer},
		"InPlaceInterruptedReasonBefore":     {InPlaceInterruptedReasonBefore, waitsOnCustomer},
		"RestoreInterruptedReason":           {RestoreInterruptedReason, waitsOnCustomer},
		"HeldRestoreInterruptedReason":       {HeldRestoreInterruptedReason, waitsOnCustomer},
		"HeldRestoreInterruptedReasonBefore": {HeldRestoreInterruptedReasonBefore, waitsOnCustomer},
		"HeldRestoreNoSpaceReason":           {HeldRestoreNoSpaceReason, waitsOnCustomer},
		"HeldRestoreFailedReason":            {HeldRestoreFailedReason, waitsOnCustomer},
		"RestoreUncopied":                    {RestoreUncopied, waitsOnStaff},
		"RestoreUncopiedBefore":              {RestoreUncopiedBefore, waitsOnStaff},
		"RestoreUnverified":                  {RestoreUnverified, waitsOnStaff},
		// These are answers of a restore; a row that held one would wait.
		"RestorePutBackFormat":          {fmt.Sprintf(RestorePutBackFormat, "2026-12-24T10:00:00Z", "b-1"), waitsOnCustomer},
		"RestorePutBackFormatBefore":    {fmt.Sprintf(RestorePutBackFormatBefore, "2026-12-24T10:00:00Z", "b-1"), waitsOnCustomer},
		"RestorePointNotFoundFormat":    {fmt.Sprintf(RestorePointNotFoundFormat, "2026-12-24T10:00:00Z", "b-1"), waitsOnCustomer},
		"RestoreReplayStalledFormat":    {fmt.Sprintf(RestoreReplayStalledFormat, "2026-12-24T10:00:00Z", "b-1"), waitsOnCustomer},
		"RestoreOnceEventFormat":        {fmt.Sprintf(putBackAnswer(&onceEventLost{event: "app.once", backupAt: "2026-10-11T00:00:00Z", cause: errors.New("x")}), "2026-12-24T10:00:00Z", "b-1"), waitsOnCustomer},
		"RestoreOpenedUncheckedReason":  {RestoreOpenedUncheckedReason, waitsOnCustomer},
		"RestoreOpenedUncheckedFormat":  {fmt.Sprintf(RestoreOpenedUncheckedFormat, "b-1"), waitsOnCustomer},
		"RestorePutBackUncheckedFormat": {fmt.Sprintf(RestorePutBackUncheckedFormat, "b-1"), waitsOnCustomer},
		"RestoreUnfinishedFormat":       {fmt.Sprintf(RestoreUnfinishedFormat, "b-1"), waitsOnStaff},
		"RestoreNotStarted":             {RestoreNotStarted, waitsOnCustomer},
		"RestoreKeptFormat":             {fmt.Sprintf(RestoreKeptFormat, "b-1"), waitsOnStaff},
		"RestoreCheckedCopyFormat":      {RestoreStoppedReason + fmt.Sprintf(RestoreCheckedCopyFormat, "b-2"), waitsOnCustomer},
		"RestoreLaterRowsReason":        {fmt.Sprintf(RestoreHeldFormat, "b-1") + RestoreLaterRowsReason, waitsOnCustomer},

		"RestoreOpenedUncheckedReasonBefore": {RestoreOpenedUncheckedReasonBefore, waitsOnCustomer},
		"RestoreOpenedUncheckedFormatBefore": {fmt.Sprintf(RestoreOpenedUncheckedFormatBefore, "b-1"), waitsOnCustomer},
		"RestoreOpeningUnknownReason":        {RestoreOpeningUnknownReason, waitsOnCustomer},
		"RestoreOpeningUnknownFormat":        {fmt.Sprintf(RestoreOpeningUnknownFormat, "b-1"), waitsOnCustomer},
		"RestoreNotOpenedReason":             {RestoreNotOpenedReason, waitsOnCustomer},
		"RestoreNotOpenedFormat":             {fmt.Sprintf(RestoreNotOpenedFormat, "b-1"), waitsOnCustomer},
		"RestorePutBackNotOpenedFormat":      {fmt.Sprintf(RestorePutBackNotOpenedFormat, "b-1"), waitsOnCustomer},
	}
}

var sentenceName = regexp.MustCompile(`^(Restore|InPlace|HeldRestore)\w*(Reason\w*|Format\w*|Uncopied\w*|Unverified|Stopped|NotStarted)$`)

func declaredRestoreSentences(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range files {
		if !strings.HasSuffix(file, "_test.go") {
			names = append(names, sentencesIn(t, file)...)
		}
	}
	return names
}

func sentencesIn(t *testing.T, file string) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	ast.Inspect(parsed, func(n ast.Node) bool {
		if spec, ok := n.(*ast.ValueSpec); ok {
			names = append(names, sentenceNames(spec)...)
		}
		return true
	})
	return names
}

func sentenceNames(spec *ast.ValueSpec) []string {
	var names []string
	for _, name := range spec.Names {
		if sentenceName.MatchString(name.Name) && !strings.HasPrefix(name.Name, "RestoreStep") {
			names = append(names, name.Name)
		}
	}
	return names
}

func TestRestoreSentences_EveryOneIsListed(t *testing.T) {
	listed, declared := restoreSentences(), declaredRestoreSentences(t)
	for _, name := range declared {
		if _, ok := listed[name]; !ok {
			t.Errorf("%s is not listed: say what the recovery pass does with it", name)
		}
	}
	if len(declared) < len(listed) {
		t.Errorf("found %d sentences declared, %d listed", len(declared), len(listed))
	}
}

func TestRestoreSentences_WhatTheRecoveryPassDoesWithEach(t *testing.T) {
	for name, c := range restoreSentences() {
		t.Run(name, func(t *testing.T) {
			project := stoppedProject()
			project.FailureReason = c.sentence
			log, err := withWritesStopped("", "dead-run")
			if err != nil {
				t.Fatal(err)
			}
			project.RollbackLog = log
			w, _ := newInPlaceWorld(t, project)
			w.stopped = true
			told := &alerts{}
			recovery := recoveryOf(w, nil)
			recovery.SetRestoreAlerter(told)

			recovery.RecoverInterruptedInPlaceRestores(context.Background())

			row := stopRowOf(t, w)
			opened := row.Status == string(domain.StatusActive)
			if opened != (c.then == backInService) || !opened && row.FailureReason != c.sentence {
				t.Errorf("%s: row %s %q", c.then, row.Status, row.FailureReason)
			}
			// The alert about a closed database closes with it, and only then.
			if (len(told.closed) == 1) != opened || w.stopped {
				t.Errorf("alerts closed %v, still closed %v", told.closed, w.stopped)
			}
		})
	}
}

// A dead run whose database cannot be opened reaches staff at once.
func TestRestoreSentences_ThePassTellsStaffOfADatabaseItCannotOpen(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepStoppingWrites
	w, _ := newInPlaceWorld(t, project)
	w.resumeErrs = []error{errInjectedStop, errInjectedStop}
	told := &alerts{}
	recovery := recoveryOf(w, nil)
	recovery.SetRestoreAlerter(told)

	recovery.RecoverInterruptedInPlaceRestores(context.Background())
	recovery.RecoverInterruptedInPlaceRestores(context.Background())

	if len(told.unopened) != 1 {
		t.Errorf("staff told %d times", len(told.unopened))
	}
}
