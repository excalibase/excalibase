package service

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// maxLogLines is the most lines one search returns, from Loki or the pod log.
const maxLogLines = 5000

// clampLogLines is how many lines one search returns, from Loki or the pod log.
func clampLogLines(lines int) int {
	if lines <= 0 {
		return 100
	}
	return min(lines, maxLogLines)
}

// logFetchLines is how many lines a read asks a source for. A search with a term asks for the whole cap, because
// the term filters after the lines are redacted and may drop most of them; the answer is cut to the lines asked
// for once it is filtered.
func logFetchLines(search LogSearch) int {
	if search.Term != "" {
		return maxLogLines
	}
	return clampLogLines(search.Lines)
}

// publicLogLines is what a customer may read of a source's raw lines: the database's own text (EXC-1080), with the
// platform's object store redacted, and then the term filters what is left, so a search cannot tell a hidden word from an absent one (EXC-1072).
// newestFirst says which end of the lines is the newest, the end the cut keeps.
func publicLogLines(raw string, search LogSearch, newestFirst bool) string {
	shown := filterLogLines(logsafe.RedactObjectStore(customerLogLines(raw)), search.Term)
	return cutLogLines(shown, clampLogLines(search.Lines), newestFirst)
}

// filterLogLines keeps the lines containing term, ignoring case.
func filterLogLines(logs, term string) string {
	if term == "" {
		return logs
	}
	needle := strings.ToLower(term)
	var sb strings.Builder
	for _, line := range strings.Split(logs, "\n") {
		if line != "" && strings.Contains(strings.ToLower(line), needle) {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// cutLogLines keeps at most n lines: the first n when the newest come first, else the last n.
func cutLogLines(logs string, n int, newestFirst bool) string {
	lines := strings.SplitAfter(strings.TrimSuffix(logs, "\n"), "\n")
	if len(lines) <= n {
		return logs
	}
	kept := lines[:n]
	if !newestFirst {
		kept = lines[len(lines)-n:]
	}
	return strings.TrimSuffix(strings.Join(kept, ""), "\n") + "\n"
}

// newestFirstText is the lines of Loki's [time, line] pairs, newest first.
func newestFirstText(values [][]string) string {
	pairs := slices.DeleteFunc(values, func(v []string) bool { return len(v) < 2 })
	at := func(pair []string) int64 {
		ns, _ := strconv.ParseInt(pair[0], 10, 64)
		return ns
	}
	slices.SortStableFunc(pairs, func(a, b []string) int { return cmp.Compare(at(b), at(a)) })
	var sb strings.Builder
	for _, pair := range pairs {
		sb.WriteString(pair[1])
		sb.WriteByte('\n')
	}
	return sb.String()
}

// shareLogLines is at most n lines of two sources, oldest first in each: the newest of both, half each, and what
// one leaves unused goes to the other. The pod log carries no times to merge them by.
func shareLogLines(first, second string, n int) string {
	a, b := logLineList(first), logLineList(second)
	fromSecond := min(len(b), max(n-len(a), n/2))
	fromFirst := min(len(a), n-fromSecond)
	var sb strings.Builder
	for _, line := range append(a[len(a)-fromFirst:], b[len(b)-fromSecond:]...) {
		sb.WriteString(line)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func logLineList(logs string) []string {
	if logs == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(logs, "\n"), "\n")
}
