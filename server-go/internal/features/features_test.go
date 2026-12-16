package features

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestStatic_EveryFeatureIsOffUnlessSwitchedOn(t *testing.T) {
	flags := NewStatic()
	for _, feature := range All() {
		if flags.Enabled(context.Background(), feature) {
			t.Errorf("%s must default to off", feature)
		}
	}
}

func TestStatic_OnlyTheNamedFeaturesAreOn(t *testing.T) {
	flags := NewStatic(Credits)
	if !flags.Enabled(context.Background(), Credits) {
		t.Error("credits was switched on")
	}
	if flags.Enabled(context.Background(), CreditBurn) {
		t.Error("creditburn was not switched on")
	}
}

func TestStatic_AnUndeclaredFeatureIsNeverOn(t *testing.T) {
	if NewStatic(Feature("timetravel")).Enabled(context.Background(), Feature("timetravel")) {
		t.Error("only declared features can be switched on")
	}
}

func TestEnabled_NilFlagsMeanEverythingOff(t *testing.T) {
	if Enabled(context.Background(), nil, Credits) {
		t.Error("no flags means no new features")
	}
}

func TestAll_NamesAreUniqueAndLowercase(t *testing.T) {
	seen := map[Feature]bool{}
	for _, feature := range All() {
		if seen[feature] {
			t.Errorf("%s declared twice", feature)
		}
		seen[feature] = true
		for i, c := range feature {
			letter := c >= 'a' && c <= 'z'
			if !letter && (i == 0 || (c != '_' && (c < '0' || c > '9'))) {
				t.Errorf("%s: feature names are a lowercase letter then letters, digits or underscores, as Studio reads them", feature)
			}
		}
	}
}

func TestAll_RetiredFlagsAreGoneAndStillReportedOn(t *testing.T) {
	declared := map[string]bool{}
	for _, feature := range All() {
		declared[string(feature)] = true
	}
	got := Snapshot(context.Background(), NewStatic())
	for _, name := range Retired {
		if declared[name] {
			t.Errorf("%s was removed and must not be declared", name)
		}
		if !got[name] {
			t.Errorf("snapshot reports retired %s as %v, want true so clients that read it still see it on", name, got[name])
		}
	}
}

func TestSnapshot_ReportsEveryDeclaredFeature(t *testing.T) {
	got := Snapshot(context.Background(), NewStatic(LimitedTrial))
	if len(got) != len(All())+len(Retired) {
		t.Fatalf("snapshot names %d features, %d are declared and %d retired", len(got), len(All()), len(Retired))
	}
	if got[string(Credits)] || !got[string(LimitedTrial)] {
		t.Errorf("snapshot: %v", got)
	}
}

func TestRequire_AnswersNotFoundWhenOff(t *testing.T) {
	reached := false
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })
	rec := httptest.NewRecorder()
	Require(NewStatic(), Credits)(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/credits", nil))
	if rec.Code != http.StatusNotFound || reached {
		t.Fatalf("off: %d, reached=%v", rec.Code, reached)
	}
}

func TestRequire_PassesThroughWhenOn(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	rec := httptest.NewRecorder()
	Require(NewStatic(Credits), Credits)(next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/credits", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("on: %d", rec.Code)
	}
}

// The cloud-console layout of Studio is the only one, so /api/config says nothing about it any more.
func TestSnapshot_HasNoStudioLayoutFlag(t *testing.T) {
	for _, feature := range All() {
		if feature == Feature("studio_v2") {
			t.Error("studio_v2 is still a declared feature")
		}
	}
	snapshot := Snapshot(context.Background(), NewStatic(All()...))
	if _, found := snapshot["studio_v2"]; found {
		t.Error("the snapshot Studio reads still names studio_v2")
	}
}
