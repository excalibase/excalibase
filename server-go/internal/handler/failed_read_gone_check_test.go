package handler

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// EXC-1422: the rule of failed_read_check_test.go for every other folder. A
// branch taken on any error must not say the thing is not there: the deletion,
// the sweep or the caller would believe it. A read that failed is returned as
// storage.ReadFailed.

var saysGone = regexp.MustCompile(`(?i)notfound|not found|does not exist|no such`)

// saysItIsNotThere: the block itself names a not-found error, status or text.
// A nested branch is judged on its own, and writeReadRefusal only answers it
// for a record that is not there.
func saysItIsNotThere(body []ast.Stmt) bool {
	found := false
	ast.Inspect(&ast.BlockStmt{List: body}, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.IfStmt, *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.FuncLit:
			return false
		case *ast.CallExpr:
			switch called := node.Fun.(type) {
			case *ast.Ident:
				// Both say it only for the error that means there is none.
				return called.Name != "writeReadRefusal" && called.Name != "notFoundAs"
			case *ast.SelectorExpr:
				// A log line may say what it likes.
				if pkg, ok := called.X.(*ast.Ident); ok && (pkg.Name == "log" || pkg.Name == "slog") {
					return false
				}
			}
		case *ast.Ident:
			found = found || saysGone.MatchString(node.Name)
		case *ast.BasicLit:
			text, err := strconv.Unquote(node.Value)
			found = found || (err == nil && saysGone.MatchString(text))
		}
		return true
	})
	return found
}

// countsAWrite: the branch looks at how many rows a write changed; that is no read.
func countsAWrite(branch *ast.IfStmt) bool {
	found := false
	if branch.Init != nil {
		ast.Inspect(branch.Init, func(n ast.Node) bool {
			if selector, ok := n.(*ast.SelectorExpr); ok {
				found = found || selector.Sel.Name == "RowsAffected"
			}
			return true
		})
	}
	return found
}

// saysGoneAfterAFailedRead names "file function" for every such branch in file.
func saysGoneAfterAFailedRead(rel string, file *ast.File) []string {
	var found []string
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if takesAFailedReadAsGone(n) {
				found = append(found, fmt.Sprintf("%s %s", rel, fn.Name.Name))
			}
			return true
		})
	}
	return found
}

func takesAFailedReadAsGone(n ast.Node) bool {
	switch branch := n.(type) {
	case *ast.IfStmt:
		return readMayHaveFailed(branch) && !countsAWrite(branch) && saysItIsNotThere(branch.Body.List)
	case *ast.CaseClause:
		return slices.ContainsFunc(branch.List, namesAnyError) && saysItIsNotThere(branch.Body)
	}
	return false
}

// eachGoFile reads every Go file of the server that is not a test. The files are
// parsed once for all the checks that read them; none may change a tree.
func eachGoFile(t *testing.T, read func(rel string, fileSet *token.FileSet, file *ast.File)) {
	t.Helper()
	files, err := serverGoFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 500 {
		t.Fatalf("only %d files read; the check looks in the wrong place", len(files))
	}
	for _, f := range files {
		read(f.rel, f.fileSet, f.file)
	}
}

type parsedGoFile struct {
	rel     string
	fileSet *token.FileSet
	file    *ast.File
}

var serverGoFiles = sync.OnceValues(func() ([]parsedGoFile, error) { return parseGoFiles("../..") })

func parseGoFiles(root string) ([]parsedGoFile, error) {
	var files []parsedGoFile
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		fileSet := token.NewFileSet()
		file, err := parser.ParseFile(fileSet, path, nil, 0)
		if err != nil {
			return err
		}
		files = append(files, parsedGoFile{filepath.ToSlash(strings.TrimPrefix(path, root+"/")), fileSet, file})
		return nil
	})
	return files, err
}

// A file no parser takes must fail the checks, not shrink what they read.
func TestTheSharedSourceReadFailsOnAFileItCannotParse(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "broken.go"), []byte("package"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := parseGoFiles(root); err == nil {
		t.Error("a broken file was read as if it were fine")
	}
	if _, err := parseGoFiles(filepath.Join(root, "missing")); err == nil {
		t.Error("a folder that is not there was read as an empty one")
	}
}

// knownGone are the branches that may say it: each with its reason.
var knownGone = map[string]knownRefusal{
	"internal/handler/org_invite_cancel.go CancelPendingInvite":  {1, "the id in the path is not a number: input, not a read"},
	"internal/handler/storage_tus.go serveTusScoped":             {1, "the upload id in the path does not open: input, not a read"},
	"internal/service/documentdb_users.go RotateMongoUser":       {1, "the username is not a valid one: input, not a read"},
	"internal/service/documentdb_users.go DeleteMongoUser":       {1, "the username is not a valid one: input, not a read"},
	"internal/service/held_backup_download.go AuthorizeDownload": {1, "the record read before has no object to link: nothing is read here"},
}

func TestNoFailedReadSaysTheThingIsNotThere(t *testing.T) {
	found := map[string]int{}
	eachGoFile(t, func(rel string, _ *token.FileSet, file *ast.File) {
		for _, place := range saysGoneAfterAFailedRead(rel, file) {
			found[place]++
		}
	})
	for place, count := range found {
		if count > knownGone[place].count {
			t.Errorf("%s: a failed read says not found (%d, %d known); return storage.ReadFailed", place, count, knownGone[place].count)
		}
	}
	for place, known := range knownGone {
		if found[place] < known.count {
			t.Errorf("%s: now %d, the list says %d; lower it", place, found[place], known.count)
		}
	}
}

func TestTheGoneCheckSeesEveryWayToWriteIt(t *testing.T) {
	cases := map[string]struct {
		body  string
		found int
	}{
		"error or nothing": {`if err != nil || x == nil { return ErrProjectNotFound }`, 1},
		"any error":        {`if err != nil { return fmt.Errorf("key not found") }`, 1},
		"wrapped with it":  {`if err != nil { return fmt.Errorf("%w: %w", ErrNotFound, err) }`, 1},
		"a format name":    {`if err != nil || x == nil { return fmt.Errorf(errProjectNotFoundFmt, id) }`, 1},
		"thrown away":      {`if x, _ := s.Find(); x == nil { return errNotFound }`, 1},
		"a switch case":    {`switch { case err != nil: return ErrNotFound }`, 1},
		"a named error":    {`if errors.Is(err, sql.ErrNoRows) { return ErrNotFound }`, 0},
		"other words":      {`if err != nil { return fmt.Errorf("Project Not Found") }`, 1},
		"does not exist":   {`if err != nil { return fmt.Errorf("the key does not exist") }`, 1},
		"no such":          {`if err != nil { return fmt.Errorf("no such key") }`, 1},
		"found nothing":    {`if x == nil { return ErrNotFound }`, 0},
		"only logged":      {`if err != nil { log.Printf("not found: %v", err) }`, 0},
		"read failed":      {`if err != nil { return storage.ReadFailed("project", err) }`, 0},
		"only no rows":     {`if err != nil { return notFoundAs(err, ErrNotFound) }`, 0},
		"rows written":     {`if n, err := r.RowsAffected(); err != nil || n == 0 { return ErrNotFound }`, 0},
		"the shared way":   {`if err != nil || x == nil { writeReadRefusal(w, err, 404, errProjectNotFound) }`, 0},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "x.go", "package x\nfunc f() {\n"+c.body+"\n}", 0)
			if err != nil {
				t.Fatal(err)
			}
			if found := saysGoneAfterAFailedRead("x.go", file); len(found) != c.found {
				t.Errorf("found %d, want %d: %s", len(found), c.found, c.body)
			}
		})
	}
}
