// testgroupsctl prints the go test calls of one test group, one tab-separated line per package:
// package, -run or -skip or all, the names for it, and the number of tests.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/excalibase/provisioning-poc/internal/testgroups"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: testgroupsctl unit|integration")
		os.Exit(2)
	}
	if err := plan(os.Stdout, ".", testgroups.Group(os.Args[1])); err != nil {
		fmt.Fprintln(os.Stderr, "testgroups:", err)
		os.Exit(1)
	}
}

func plan(out io.Writer, root string, group testgroups.Group) error {
	if group != testgroups.Unit && group != testgroups.Integration {
		return fmt.Errorf("unknown group %q", group)
	}
	tests, err := testgroups.Classify(root)
	if err != nil {
		return err
	}
	runs, err := testgroups.Plan(tests, group)
	if err != nil {
		return err
	}
	for _, run := range runs {
		flag, names := run.Flag, run.Pattern
		if flag == "" {
			flag, names = "all", "."
		}
		if _, err := fmt.Fprintf(out, "%s\t%s\t%s\t%d\n", run.Dir, flag, names, run.Tests); err != nil {
			return err
		}
	}
	return nil
}
