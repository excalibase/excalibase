// Command wfeval evaluates the expressions of one workflow task. The server
// starts it once per task, so that an expression can only take down its own
// process. It is not run by hand.
package main

import (
	"os"

	"github.com/excalibase/provisioning-poc/internal/workflow/tmpl"
)

func main() { os.Exit(tmpl.WorkerMain(os.Args[1:], os.Stdin, os.Stdout)) }
