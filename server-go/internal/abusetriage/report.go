package abusetriage

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

// Verdicts, confidences and the evidence basis a report may carry. The agent
// has no word for an action: only a judgement.
const (
	VerdictLikelyAbuse = "likely_abuse"
	VerdictLikelyLegit = "likely_legit"
	VerdictUnclear     = "unclear"

	ConfidenceLow    = "low"
	ConfidenceMedium = "medium"
	ConfidenceHigh   = "high"

	// BasisImageLink: the image string or its registry page named the source repository.
	BasisImageLink = "image_link"
	// BasisNameSearch: a code search for the repository name found it, which is a lead and no more.
	BasisNameSearch = "name_search"
	// BasisNone: no public source was found; the report rests on the numbers, ports and variable names.
	BasisNone = "none"
)

// Caps on what a report may carry.
const (
	MaxSummary   = 2000
	MaxSources   = 10
	maxSourceLen = 300
	maxModelLen  = 64
)

// ErrInvalidReport is what a report that breaks the schema matches; handlers answer it 422.
var ErrInvalidReport = errors.New("invalid triage report")

var (
	verdicts    = map[string]bool{VerdictLikelyAbuse: true, VerdictLikelyLegit: true, VerdictUnclear: true}
	confidences = map[string]bool{ConfidenceLow: true, ConfidenceMedium: true, ConfidenceHigh: true}
	bases       = map[string]bool{BasisImageLink: true, BasisNameSearch: true, BasisNone: true}
	// families are the protocol families the agent names, plus legit and unknown.
	families = map[string]bool{
		"vless-ws": true, "trojan": true, "shadowsocks": true, "hysteria2": true, "argo-tunnel": true,
		"nezha-agent": true, "ad-bot": true, "miner": true, "legit": true, "unknown": true,
	}
	// sourceHosts are the only places a report may cite; none of them is a registry blob or manifest.
	sourceHosts = map[string]bool{"github.com": true, "api.github.com": true, "hub.docker.com": true}
	modelName   = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	markupTag   = regexp.MustCompile(`<[^>]*>`)
)

// Report is what the agent says about one review: a judgement and the evidence for it.
type Report struct {
	Model      string   `json:"model"`
	Verdict    string   `json:"verdict"`
	Family     string   `json:"family"`
	Confidence string   `json:"confidence"`
	Basis      string   `json:"basis"`
	Summary    string   `json:"summary"`
	Sources    []string `json:"sources"`
}

// Normalize checks the report against the schema and returns the form that is stored.
// A verdict that rests on a name search alone is lowered to unclear/low, and capped says so.
func (r Report) Normalize() (normalized Report, capped bool, err error) {
	if err := r.checkEnums(); err != nil {
		return Report{}, false, err
	}
	summary, err := plainSummary(r.Summary)
	if err != nil {
		return Report{}, false, err
	}
	if err := checkSources(r.Sources); err != nil {
		return Report{}, false, err
	}
	if !modelName.MatchString(r.Model) {
		return Report{}, false, invalid("model must be 1 to %d letters, digits, dot, dash or underscore", maxModelLen)
	}
	r.Summary = summary
	if r.Sources == nil {
		r.Sources = []string{}
	}
	if r.Basis == BasisNameSearch && r.Verdict == VerdictLikelyAbuse {
		r.Verdict, r.Confidence, capped = VerdictUnclear, ConfidenceLow, true
	}
	return r, capped, nil
}

func (r Report) checkEnums() error {
	switch {
	case !verdicts[r.Verdict]:
		return invalid("verdict must be likely_abuse, likely_legit or unclear")
	case !families[r.Family]:
		return invalid("family is not one of the known families")
	case !confidences[r.Confidence]:
		return invalid("confidence must be low, medium or high")
	case !bases[r.Basis]:
		return invalid("basis must be image_link, name_search or none")
	}
	return nil
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidReport, fmt.Sprintf(format, args...))
}

// plainSummary drops markup and refuses control characters, so the console can show it as text.
func plainSummary(raw string) (string, error) {
	for _, char := range raw {
		if hiddenChar(char) && char != '\n' && char != '\t' {
			return "", invalid("summary may not hold control characters")
		}
	}
	text := strings.TrimSpace(strings.NewReplacer("<", "", ">", "").Replace(markupTag.ReplaceAllString(raw, "")))
	if text == "" {
		return "", invalid("summary is required")
	}
	if len(text) > MaxSummary {
		return "", invalid("summary may be at most %d characters", MaxSummary)
	}
	return text, nil
}

// hiddenChar is a control or invisible format character (bidi overrides, zero-width): it could
// disguise text in the console.
func hiddenChar(char rune) bool { return unicode.IsControl(char) || unicode.Is(unicode.Cf, char) }

func checkSources(sources []string) error {
	if len(sources) > MaxSources {
		return invalid("at most %d sources", MaxSources)
	}
	for _, source := range sources {
		if strings.IndexFunc(source, hiddenChar) >= 0 {
			return invalid("a source may not hold control or invisible characters")
		}
		parsed, err := url.Parse(source)
		if err != nil || len(source) > maxSourceLen || parsed.Scheme != "https" || parsed.User != nil || !sourceHosts[parsed.Host] {
			return invalid("a source must be an https link on github.com or hub.docker.com")
		}
		if strings.HasPrefix(parsed.Path, "/repos/") && strings.Contains(parsed.Path, "/git/") {
			return invalid("a source may not point at a git object")
		}
	}
	return nil
}

// Families is the set of family names a report may carry.
func Families() map[string]bool {
	out := make(map[string]bool, len(families))
	for name := range families {
		out[name] = true
	}
	return out
}
