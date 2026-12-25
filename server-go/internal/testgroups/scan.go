// Package testgroups sorts the repository's tests into the two groups CI runs apart: unit (needs
// nothing) and integration (needs a container or a database). The group follows from the build tag
// and from what the test's code, its helpers and its TestMain start; in doubt it is integration.
package testgroups

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// file is one parsed Go file and the builds CI makes that hold it.
type file struct {
	dir       string // "./internal/x"
	syntax    *ast.File
	isTest    bool
	inBuild   [builds]bool
	buildLine string
}

// The two builds CI tests: without tags and with -tags=integration, both under -race.
const (
	untagged = iota
	integration
	builds
)

var buildTags = [builds][]string{{"race"}, {"race", "integration"}}

var testRoots = []string{"internal", "pkg", "cmd"}

var buildComment = regexp.MustCompile(`(?m)^//go:build .*$`)

func scan(root string) ([]*file, error) {
	var files []*file
	for _, top := range testRoots {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, entry fs.DirEntry, err error) error {
			if os.IsNotExist(err) {
				return fs.SkipDir
			}
			if err != nil || entry.IsDir() && entry.Name() == "testdata" {
				return skipOr(err)
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			parsed, err := parse(root, path)
			files = append(files, parsed)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func skipOr(err error) error {
	if err != nil {
		return err
	}
	return fs.SkipDir
}

func parse(root, path string) (*file, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	syntax, err := parser.ParseFile(token.NewFileSet(), path, source, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(root, filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	parsed := &file{
		dir: "./" + filepath.ToSlash(relative), syntax: syntax,
		isTest: strings.HasSuffix(path, "_test.go"), buildLine: buildComment.FindString(string(source)),
	}
	for index, tags := range buildTags {
		context := build.Default
		context.GOOS, context.GOARCH, context.BuildTags = "linux", "amd64", tags
		match, err := context.MatchFile(filepath.Dir(path), filepath.Base(path))
		if err != nil {
			return nil, err
		}
		parsed.inBuild[index] = match
	}
	return parsed, nil
}
