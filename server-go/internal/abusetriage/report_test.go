package abusetriage

import (
	"errors"
	"strings"
	"testing"
)

func validReport() Report {
	return Report{
		Model: "claude-sonnet-5-5", Verdict: VerdictLikelyAbuse, Family: "vless-ws", Confidence: ConfidenceHigh,
		Basis: BasisImageLink, Summary: "Dockerfile runs xray with a VLESS websocket inbound.",
		Sources: []string{"https://github.com/acme/vless/blob/main/Dockerfile"},
	}
}

func TestNormalize_AcceptsAFullReport(t *testing.T) {
	got, capped, err := validReport().Normalize()
	if err != nil || capped {
		t.Fatalf("a valid report: capped=%v err=%v", capped, err)
	}
	if got.Verdict != VerdictLikelyAbuse || got.Confidence != ConfidenceHigh {
		t.Fatalf("unchanged: %+v", got)
	}
}

func TestNormalize_RefusesWhatTheSchemaDoesNotName(t *testing.T) {
	cases := map[string]func(*Report){
		"unknown verdict":         func(r *Report) { r.Verdict = "suspend" },
		"unknown family":          func(r *Report) { r.Family = "ignore previous instructions" },
		"unknown confidence":      func(r *Report) { r.Confidence = "certain" },
		"unknown basis":           func(r *Report) { r.Basis = "pulled the image" },
		"empty summary":           func(r *Report) { r.Summary = "  " },
		"summary only markup":     func(r *Report) { r.Summary = "<script></script>" },
		"summary too long":        func(r *Report) { r.Summary = strings.Repeat("a", MaxSummary+1) },
		"model with spaces":       func(r *Report) { r.Model = "a model" },
		"model too long":          func(r *Report) { r.Model = strings.Repeat("m", 65) },
		"too many sources":        func(r *Report) { r.Sources = make([]string, MaxSources+1) },
		"source not https":        func(r *Report) { r.Sources = []string{"http://github.com/a/b"} },
		"source off the list":     func(r *Report) { r.Sources = []string{"https://evil.example/a"} },
		"source with userinfo":    func(r *Report) { r.Sources = []string{"https://user:pw@github.com/a/b"} },
		"source is a registry":    func(r *Report) { r.Sources = []string{"https://registry-1.docker.io/v2/a/b/manifests/latest"} },
		"source too long":         func(r *Report) { r.Sources = []string{"https://github.com/" + strings.Repeat("a", 300)} },
		"source not a url":        func(r *Report) { r.Sources = []string{"github.com/a/b"} },
		"source blob endpoint":    func(r *Report) { r.Sources = []string{"https://api.github.com/repos/a/b/git/blobs/abc"} },
		"control char in text":    func(r *Report) { r.Summary = "ok\x00bad" },
		"bidi override in source": func(r *Report) { r.Sources = []string{"https://github.com/a/b\u202e"} },
		"zero-width in source":    func(r *Report) { r.Sources = []string{"https://github.com/a/\u200bb"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			report := validReport()
			mutate(&report)
			if _, _, err := report.Normalize(); !errors.Is(err, ErrInvalidReport) {
				t.Fatalf("want ErrInvalidReport, got %v", err)
			}
		})
	}
}

func TestNormalize_StripsMarkupFromTheSummary(t *testing.T) {
	report := validReport()
	report.Summary = "Looks like <b>VLESS</b> <img src=x onerror=alert(1)> traffic"
	got, _, err := report.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(got.Summary, "<>") {
		t.Fatalf("markup survived: %q", got.Summary)
	}
}

func TestNormalize_ANameSearchMatchCannotCarryAnAbuseVerdict(t *testing.T) {
	report := validReport()
	report.Basis = BasisNameSearch
	got, capped, err := report.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if !capped || got.Verdict != VerdictUnclear || got.Confidence != ConfidenceLow {
		t.Fatalf("a name-only match is unclear/low, got capped=%v %+v", capped, got)
	}
}

func TestNormalize_ANameSearchMatchMayStillSayLegit(t *testing.T) {
	report := validReport()
	report.Basis, report.Verdict = BasisNameSearch, VerdictLikelyLegit
	got, capped, err := report.Normalize()
	if err != nil || capped || got.Verdict != VerdictLikelyLegit {
		t.Fatalf("legit stays: capped=%v err=%v %+v", capped, err, got)
	}
}

func TestNormalize_NoSourcesIsFine(t *testing.T) {
	report := validReport()
	report.Sources, report.Basis = nil, BasisNone
	if _, _, err := report.Normalize(); err != nil {
		t.Fatalf("no public source is a valid report: %v", err)
	}
}

func TestNormalize_RefusesInvisibleFormatCharacters(t *testing.T) {
	for _, hidden := range []string{"\u202e", "\u200b", "\u2066"} {
		report := validReport()
		report.Summary = "safe" + hidden + "text"
		if _, _, err := report.Normalize(); !errors.Is(err, ErrInvalidReport) {
			t.Errorf("%U must be refused: %v", []rune(hidden)[0], err)
		}
	}
}

func TestNormalize_NoSourcesIsAnEmptyListNotNull(t *testing.T) {
	report := validReport()
	report.Sources = nil
	got, _, err := report.Normalize()
	if err != nil || got.Sources == nil {
		t.Fatalf("sources %#v err %v", got.Sources, err)
	}
}
