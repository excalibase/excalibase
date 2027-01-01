package postgres

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const verb = `\b(?:insert\s+into|update(?:\s+only)?|delete\s+from(?:\s+only)?|merge\s+into|truncate(?:\s+table)?(?:\s+only)?|copy)\s+`

var (
	lockOnly = regexp.MustCompile(`(?i)\bfor\s+(no\s+key\s+)?update\b|\bdo\s+update\s+set\b`)
	// writesKept is a statement that changes the standing or the apps a release starts, whatever schema or quotes it has.
	writesKept = regexp.MustCompile(`(?i)` + verb + `(?:"?\w+"?\.)?"?abuse_suspension(?:s|_apps)\b`)
	writesWork = regexp.MustCompile(`(?i)` + verb + `(?:"?\w+"?\.)?"?due_work\b`)
	accountRow = regexp.MustCompile(`(?i)\baccount_(close|open|%)`)
	// A statement put together from pieces: one ends where the table's name belongs, another is only a name.
	openVerb = regexp.MustCompile(`(?i)` + verb + "[`\"]$|" + verb + `(?:"?\w+"?\.)?"?(?:%\[?\d*\]?[sqv])`)
	bareName = regexp.MustCompile("(?i)^[`\"](?:\\w+\\.)?(?:abuse_suspensions|abuse_suspension_apps)\\b")
	// accountKinds are the Go names of the account rows; mayNameKinds use them outside onAccount without writing.
	accountKinds = map[string]bool{"DueAccountClose": true, "DueAccountOpen": true}
	mayNameKinds = map[string]string{
		"DueAccountClose": "the name itself", "DueAccountOpen": "the name itself", "UseQueue": "says which kinds this server takes",
		"Handle": "reads the kind of a claimed row", "NoteStop": "noteIf goes through onAccount", "NoteOpening": "noteIf goes through onAccount",
		// They only note a pass, which reads the owner's standing when it runs (EXC-1589).
		"GrantOrgOwnerInTx": "in the transfer's transaction", "moveOwnerBack": "in the undo's transaction",
	}
)

// writesSuspension says whether the texts of one function, or of one constant, change what a suspension or release keeps.
func writesSuspension(texts []string) bool {
	kept, work, row, open, bare := false, false, false, false, false
	for _, text := range texts {
		text = lockOnly.ReplaceAllString(text, "")
		kept = kept || writesKept.MatchString(text)
		work = work || writesWork.MatchString(text)
		row = row || accountRow.MatchString(text)
		open = open || openVerb.MatchString(text)
		bare = bare || bareName.MatchString(text)
	}
	return kept || work && row || open && bare
}

// mayWrite are the places that write without onAccount, each with its reason.
var mayWrite = map[string]string{
	"Suspend":             "changes the standing: its first statement updates the account's row, which locks it",
	"UnsuspendInTx":       "changes the standing: its first statement locks the account's row",
	"recordSuspendedApps": "runs in the transaction of Suspend or RecordSuspendedApps",
	"startOver":           "runs in the transaction of Suspend or UnsuspendInTx",
	"noteAccountWorkTx":   "runs in the transaction of Suspend, UnsuspendInTx or onAccount",
	"ClaimMail":           "only mail_sent_at",
	"ReleaseMail":         "only mail_sent_at",
	"updateAbuseSQL":      "only the mail address, when it is made unreadable",
}

func TestSuspensionTablesAreWrittenOnlyThroughOnAccount(t *testing.T) {
	seen := map[string]bool{}
	err := filepath.WalkDir("../../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			for name, node := range parts(decl) {
				checkWrites(t, path, name, node, seen)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for name := range mayWrite {
		if !seen[name] {
			t.Errorf("%s may write but does not: take it off the list", name)
		}
	}
}

// checkWrites reports one function or constant that writes outside onAccount, and notes in seen that it writes.
func checkWrites(t *testing.T, path, name string, node ast.Node, seen map[string]bool) {
	t.Helper()
	texts, kind, locked := []string{}, false, false
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			texts = append(texts, n.Value)
		case *ast.Ident:
			kind = kind || accountKinds[n.Name]
		case *ast.SelectorExpr:
			locked = locked || n.Sel.Name == "onAccount"
		}
		return true
	})
	if kind && !locked && mayWrite[name] == "" && mayNameKinds[name] == "" {
		t.Errorf("%s: %s uses the kind of an account's row outside onAccount", path, name)
	}
	writes := writesSuspension(texts)
	if writes && !locked && mayWrite[name] == "" {
		t.Errorf("%s: %s writes what a suspension or release keeps, outside onAccount", path, name)
	}
	if writes {
		seen[name] = true
	}
}

// parts names a function, or each constant and variable of a declaration.
func parts(decl ast.Decl) map[string]ast.Node {
	out := map[string]ast.Node{}
	switch decl := decl.(type) {
	case *ast.FuncDecl:
		out[decl.Name.Name] = decl
	case *ast.GenDecl:
		for _, spec := range decl.Specs {
			if value, ok := spec.(*ast.ValueSpec); ok {
				out[value.Names[0].Name] = value
			}
		}
	}
	return out
}

// The ways another person may write such a statement; reading and locking are none.
func TestTheGuardOfTheSuspensionTablesKnowsEverySpelling(t *testing.T) {
	for text, want := range map[string]bool{
		"`DELETE FROM abuse_suspensions WHERE user_id = $1`":                true,
		"`delete\n\tfrom only public.abuse_suspension_apps`":                true,
		"`UPDATE \"abuse_suspension_apps\" SET x = 1`":                      true,
		"`MERGE INTO abuse_suspensions s USING x`":                          true,
		"`TRUNCATE TABLE abuse_suspension_apps`":                            true,
		"`COPY abuse_suspensions FROM STDIN`":                               true,
		"`DELETE FROM `|\"abuse_suspension_apps\"":                          true,
		"`UPDATE %s SET x = 1`|\"abuse_suspensions\"":                       true,
		"`DELETE FROM due_work WHERE kind = $1`|\"account_close\"":          true,
		"`SELECT 1 FROM abuse_suspensions FOR UPDATE`":                      false,
		"`SELECT count(*) FROM abuse_suspension_apps`":                      false,
		"`INSERT INTO account_deletions SELECT 1 FROM abuse_suspensions s`": false,
		"`UPDATE due_work SET due_at = $1 WHERE kind = 'backup'`":           false,
	} {
		if got := writesSuspension(strings.Split(text, "|")); got != want {
			t.Errorf("%s: writes = %v, want %v", text, got, want)
		}
	}
}
