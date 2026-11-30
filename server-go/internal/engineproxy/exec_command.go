package engineproxy

import (
	"slices"
	"strings"
)

const (
	// AppLabel marks the containers that run a customer's app.
	AppLabel = "excalibase.app"
	// AppProbePath is the one binary the platform runs inside an app: its readiness probe.
	AppProbePath = "/.excalibase/probe"
	// walArchiveDir is where a database container keeps WAL waiting to be shipped.
	walArchiveDir = "/walarchive"
)

// databaseTools are the commands the platform runs inside its database and sidecar containers.
// A shell is among them because several steps run a script, so only its two spellings are admitted.
var databaseTools = []string{"pg_isready", "psql", "pg_dump", "pg_basebackup", "mysql", "wal-g", "rm", "sh", "bash"}

// isTenantContainer reports whether a container runs a customer's code or a tool of the platform's
// that is not a database: a project's database and watcher carry no component label.
func isTenantContainer(labels map[string]string) bool {
	return labels[componentLabel] != "" || labels[AppLabel] != ""
}

// CheckExecCommand refuses an exec that runs anything the platform does not run. A tenant container is
// the customer's code, so the only exec into it is the readiness probe; the platform's own containers
// take the tools in databaseTools. The environment and working directory are the platform's
// to set only for wal-g, which reads its storage settings from the environment.
func CheckExecCommand(body []byte, tenantContainer bool) error {
	exec, err := decodeSpelled("exec create", body, execNames...)
	if err != nil {
		return err
	}
	argv, err := commandOf(exec["Cmd"])
	if err != nil {
		return err
	}
	if tenantContainer {
		if argv[0] != AppProbePath {
			return refuse("a tenant container takes only its readiness probe, not %q", argv[0])
		}
		return refuseEnvironment(exec)
	}
	if !slices.Contains(databaseTools, argv[0]) {
		return refuse("exec of %q is not a command provisioning runs", argv[0])
	}
	if err := checkToolArguments(argv); err != nil {
		return err
	}
	if argv[0] == "wal-g" {
		return nil
	}
	return refuseEnvironment(exec)
}

// commandOf reads Cmd as a non-empty list of strings.
func commandOf(value any) ([]string, error) {
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return nil, refuse("exec names the command to run as a list of strings")
	}
	argv := make([]string, len(list))
	for i, item := range list {
		word, isString := item.(string)
		if !isString {
			return nil, refuse("exec names the command to run as a list of strings")
		}
		argv[i] = word
	}
	return argv, nil
}

func refuseEnvironment(exec map[string]any) error {
	if !isUnset(exec["Env"]) {
		return refuse("exec may not set the environment")
	}
	if !isUnset(exec["WorkingDir"]) {
		return refuse("exec may not set the working directory")
	}
	return nil
}

// checkToolArguments narrows the tools that do more than their name says.
func checkToolArguments(argv []string) error {
	switch argv[0] {
	case "sh":
		if len(argv) == 2 && argv[1] == "-s" || len(argv) == 3 && argv[1] == "-c" {
			return nil
		}
		return refuse("sh takes -s or -c <script>")
	case "bash":
		if len(argv) == 3 && argv[1] == "-c" {
			return nil
		}
		return refuse("bash takes -c <script>")
	case "rm":
		return checkWALRemoval(argv[1:])
	}
	return nil
}

// checkWALRemoval admits only `rm -f -- <files in the WAL archive>`.
func checkWALRemoval(args []string) error {
	if len(args) < 3 || args[0] != "-f" || args[1] != "--" {
		return refuse("rm takes -f -- and files of %s", walArchiveDir)
	}
	for _, file := range args[2:] {
		name, inArchive := strings.CutPrefix(file, walArchiveDir+"/")
		if !inArchive || name == "" || strings.Contains(name, "/") || name == ".." || name == "." {
			return refuse("rm may remove only files directly in %s, not %q", walArchiveDir, file)
		}
	}
	return nil
}
