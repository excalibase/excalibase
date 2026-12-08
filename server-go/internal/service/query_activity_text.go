package service

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// activityTextMax caps the statement text shown for a running session.
const activityTextMax = 2000

// normalizedStatements are the kinds pg_stat_statements rewrites constants out of. Any other (utility) statement,
// CREATE ROLE ... PASSWORD 'x' above all, is kept verbatim there, so its text is never shown.
var normalizedStatements = regexp.MustCompile(`(?i)^(select|insert|update|delete|with|merge|values|table)\b`)

// dollarQuote is the opening of a dollar-quoted string, $$ or $tag$; $1 is a parameter, not one.
var dollarQuote = regexp.MustCompile(`\$(?:[A-Za-z_\x{80}-\x{10FFFF}][A-Za-z_0-9\x{80}-\x{10FFFF}]*)?\$`)

// activityText is the statement text that may be shown for a session, and whether there is any. It is taken only
// from pg_stat_statements, where constants are already replaced by $1; this is the second lock on that door. Comments
// are dropped (pg_stat_statements keeps them, and a comment can say anything), and text that still holds a quote or a
// dollar quote is not shown at all: nothing here tries to mask a literal.
func activityText(normalized string) (string, bool) {
	stripped, ok := withoutComments(normalized)
	stripped = strings.TrimSpace(stripped)
	if !ok || stripped == "" || !normalizedStatements.MatchString(stripped) || dollarQuote.MatchString(stripped) {
		return "", false
	}
	if len(stripped) > activityTextMax {
		cut := activityTextMax
		for cut > 0 && !utf8.RuneStart(stripped[cut]) {
			cut--
		}
		stripped = stripped[:cut]
	}
	return stripped, true
}

// withoutComments drops -- and nested /* */ comments, keeps double-quoted identifiers whole, and reports false
// at the first single quote outside either: a string literal that normalization left in.
func withoutComments(text string) (string, bool) {
	var out strings.Builder
	for i := 0; i < len(text); {
		switch {
		case strings.HasPrefix(text[i:], "--"):
			end := strings.IndexByte(text[i:], '\n')
			if end < 0 {
				return out.String(), true
			}
			i += end
			out.WriteByte(' ')
		case strings.HasPrefix(text[i:], "/*"):
			i = endOfBlockComment(text, i)
			out.WriteByte(' ')
		case text[i] == '"':
			end := endOfIdentifier(text, i)
			out.WriteString(text[i:end])
			i = end
		case text[i] == '\'':
			return "", false
		default:
			out.WriteByte(text[i])
			i++
		}
	}
	return out.String(), true
}

// endOfBlockComment is the index just past the comment that opens at start; an unclosed one runs to the end.
func endOfBlockComment(text string, start int) int {
	depth := 0
	for i := start; i < len(text); {
		switch {
		case strings.HasPrefix(text[i:], "/*"):
			depth++
			i += 2
		case strings.HasPrefix(text[i:], "*/"):
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return len(text)
}

// endOfIdentifier is the index just past the double-quoted identifier that opens at start.
func endOfIdentifier(text string, start int) int {
	for i := start + 1; i < len(text); i++ {
		if text[i] != '"' {
			continue
		}
		if i+1 < len(text) && text[i+1] == '"' {
			i++
			continue
		}
		return i + 1
	}
	return len(text)
}

// LockNode is one session in the lock-wait tree and the sessions waiting on it.
type LockNode struct {
	PID        int    `json:"pid"`
	Role       string `json:"role,omitempty"`
	State      string `json:"state,omitempty"`
	WaitEvent  string `json:"waitEvent,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
	// Hidden is a blocker that is not one of this project's own sessions: only its pid is shown.
	Hidden   bool       `json:"hidden,omitempty"`
	Blocking []LockNode `json:"blocking,omitempty"`
}

// lockTree arranges the sessions by who blocks whom, each pid exactly once. pg_blocking_pids lists every session
// ahead in a lock queue too, so N waiters on one row are each blocked by all the ones before them: the same pid
// would sit under many parents and the tree would hold 2^(N-1) nodes. Here a session hangs under the first blocker
// that reaches it (depth-first, lowest pid first, which follows the queue), and its full blocker list stays on the
// session. Roots are the blockers nobody is blocking; a cycle with no way in (a deadlock about to be broken) is
// rooted at its lowest pid, beside any other roots.
func lockTree(sessions []ActivitySession) []LockNode {
	byPID := map[int]ActivitySession{}
	waiters := map[int][]int{}
	blocked := map[int]bool{}
	for _, session := range sessions {
		byPID[session.PID] = session
		for _, blocker := range uniquePIDs(session.BlockedBy) {
			waiters[blocker] = append(waiters[blocker], session.PID)
			blocked[session.PID] = true
		}
	}
	blockers := make([]int, 0, len(waiters))
	for pid, list := range waiters {
		slices.Sort(list)
		blockers = append(blockers, pid)
	}
	slices.Sort(blockers)
	seen := map[int]bool{}
	tree := []LockNode{}
	for _, pid := range blockers {
		if !blocked[pid] {
			tree = append(tree, lockNode(pid, byPID, waiters, seen))
		}
	}
	for _, pid := range blockers {
		if !seen[pid] {
			tree = append(tree, lockNode(pid, byPID, waiters, seen))
		}
	}
	return tree
}

func uniquePIDs(pids []int) []int {
	out := slices.Clone(pids)
	slices.Sort(out)
	return slices.Compact(out)
}

func lockNode(pid int, byPID map[int]ActivitySession, waiters map[int][]int, seen map[int]bool) LockNode {
	session, known := byPID[pid]
	node := LockNode{PID: pid, Hidden: !known}
	if known {
		node.Role, node.State, node.WaitEvent, node.DurationMs = session.Role, session.State, session.WaitEvent, session.DurationMs
	}
	seen[pid] = true
	for _, next := range waiters[pid] {
		if !seen[next] {
			node.Blocking = append(node.Blocking, lockNode(next, byPID, waiters, seen))
		}
	}
	return node
}
