package domain

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Only staff can change an organisation's plan, so no text of the server may offer that as a way out, nor a
// bigger size or disk that a customer cannot choose (EXC-1640).
var offersAPlan = regexp.MustCompile(`(?i)\b(?:moves?|switch|upgrade)\b[^.;]{0,40}\bto (?:a|another)\b[^.;]{0,20}\bplans?\b` +
	`|(?:^|[.;,] |\bor )change (?:the|your|the organi[sz]ation's) plan\b` +
	`|\bupgrad(?:e|ing) your plan\b|\bor upgrade(?:[.;]|$)|\buse a (?:larger|bigger) plan\b|\bon a paid plan\b` +
	`|\bmove\b[^.;]{0,30}\bto a bigger (?:size|disk)\b`)

var spaces = regexp.MustCompile(`\s+`)

// textsOf are the texts of one Go file, strings joined with + read as one and comments never read.
func textsOf(t *testing.T, name string, source any) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var texts []string
	ast.Inspect(file, func(node ast.Node) bool {
		expr, ok := node.(ast.Expr)
		if !ok {
			return true
		}
		text, whole := joined(expr)
		if text != "" {
			texts = append(texts, spaces.ReplaceAllString(text, " "))
		}
		return !whole
	})
	return texts
}

// joined is the text of a literal or of a chain of + with literals in it; a part that is no literal reads as
// a gap. whole says there is nothing left to look into.
func joined(expr ast.Expr) (text string, whole bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", true
		}
		value, err := strconv.Unquote(e.Value)
		return value, err == nil
	case *ast.ParenExpr:
		return joined(e.X)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return "", false
		}
		left, leftWhole := joined(e.X)
		right, rightWhole := joined(e.Y)
		if left == "" && right == "" {
			return "", false
		}
		if !leftWhole {
			left += " "
		}
		return left + right, leftWhole && rightWhole
	}
	return "", false
}

// reportOffers fails the test once for each offer a file makes.
func reportOffers(t *testing.T, path string) {
	t.Helper()
	offers := map[string]bool{}
	for _, text := range textsOf(t, path, nil) {
		if offer := offersAPlan.FindString(text); offer != "" && !offers[offer] {
			offers[offer] = true
			t.Errorf("%s offers %q", path, offer)
		}
	}
}

func TestNoTextOffersAPlanNobodyCanChoose(t *testing.T) {
	read := 0
	for _, root := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			read++
			reportOffers(t, path)
			return nil
		})
		if err != nil {
			t.Fatalf("read the sources under %s: %v", root, err)
		}
	}
	if read < 100 {
		t.Fatalf("only %d source files read", read)
	}
}

func TestThePlanGuardSeesAnOfferAndLeavesHonestWordsAlone(t *testing.T) {
	for source, want := range map[string]bool{
		`"delete one, or move to a larger " + "plan"`:              true,
		`"delete one, or move to a " + name + " larger plan"`:      true,
		`"move the database to a plan with a bigger disk"`:         true,
		"`delete one, or move to a higher\n plan`":                 true,
		`"Upgrading your plan lifts the limit."`:                   true,
		`"remove a preview or upgrade"`:                            true,
		`"Too small. Change the plan or make the app smaller."`:    true,
		`"(FREE); change the organization's plan instead"`:         true,
		`"make the disk larger on a paid plan"`:                    true,
		`"or move the database to a bigger size. "`:                true,
		`"Paid plans have a higher limit."`:                        false,
		`"Staff can change the organization's plan."`:              false,
		`"You cannot change the plan yourself. Write to support."`: false,
		`"a bigger disk always works"`:                             false,
		`"The database moves onto the STANDARD plan."`:             false,
		`"ok" /* move to a larger plan */ // move to a paid plan`:  false,
	} {
		found := false
		for _, text := range textsOf(t, "planted.go", "package p\nvar x = "+source+"\n") {
			found = found || offersAPlan.MatchString(text)
		}
		if found != want {
			t.Errorf("%s: an offer found = %v, want %v", source, found, want)
		}
	}
}
