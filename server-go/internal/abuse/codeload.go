package abuse

import (
	"errors"
	"sort"
	"strings"
)

// ErrEnvLoadsCode is what a refused environment's error matches; handlers answer it 400.
var ErrEnvLoadsCode = errors.New("an environment variable loads code")

// CodeLoadRefusal is a refusal for environment variables that run code the
// image does not hold: inline, from a URL, or from a place any process may write.
type CodeLoadRefusal struct{ Variables []string }

// Error names the variables, never their values, so it can be shown to the user.
func (e *CodeLoadRefusal) Error() string {
	return ErrEnvLoadsCode.Error() + ": " + strings.Join(e.Variables, ", ") +
		" loads code inline or from a URL or a temporary path, which is not allowed. Put the code in your image and point to it by its path; if this is a mistake, contact support"
}

func (e *CodeLoadRefusal) Unwrap() error { return ErrEnvLoadsCode }

// remoteSchemes load code that is not in the image.
var remoteSchemes = []string{"data:", "http://", "https://", "ftp://"}

// writablePaths are where any process, or a download, can put a file.
var writablePaths = []string{"/tmp/", "/var/tmp/", "/dev/shm/", "/proc/"}

// nodeCodeFlags are the Node.js options that load a module before the program runs.
var nodeCodeFlags = map[string]bool{"--import": true, "--require": true, "-r": true, "--loader": true, "--experimental-loader": true}

// javaCodeFlags are the JVM options that load an agent before main.
var javaCodeFlags = []string{"-javaagent:", "-agentpath:"}

// untrustedLocation says whether a location is inline, remote, or a writable path.
func untrustedLocation(location string) bool {
	location = strings.ToLower(strings.Trim(strings.TrimSpace(location), `"'`))
	location = strings.TrimPrefix(location, "file://")
	for _, prefix := range remoteSchemes {
		if strings.HasPrefix(location, prefix) {
			return true
		}
	}
	for _, prefix := range writablePaths {
		if strings.HasPrefix(location, prefix) {
			return true
		}
	}
	return false
}

// LoadsCode says whether setting the variable to the value makes a program
// run code from outside the image: Node's NODE_OPTIONS preload flags, a JVM
// agent, Python's startup file, a preloaded library or Bash's startup file.
// Names are case sensitive, as they are in the process environment.
func LoadsCode(name, value string) bool {
	switch name {
	case "NODE_OPTIONS":
		return nodeOptionsLoadCode(value)
	case "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "_JAVA_OPTIONS":
		return javaOptionsLoadCode(value)
	case "PYTHONSTARTUP", "LD_PRELOAD", "BASH_ENV":
		return untrustedLocation(value)
	}
	return false
}

func nodeOptionsLoadCode(value string) bool {
	fields := strings.Fields(value)
	for i, field := range fields {
		flag, argument, joined := strings.Cut(field, "=")
		if !nodeCodeFlags[strings.ToLower(flag)] {
			continue
		}
		if !joined && i+1 < len(fields) {
			argument = fields[i+1]
		}
		if untrustedLocation(argument) {
			return true
		}
	}
	return false
}

func javaOptionsLoadCode(value string) bool {
	for _, field := range strings.Fields(value) {
		for _, flag := range javaCodeFlags {
			if rest, found := strings.CutPrefix(field, flag); found && untrustedLocation(rest) {
				return true
			}
		}
	}
	return false
}

// CodeLoadVariables are the variables of an environment that load outside code, sorted.
func CodeLoadVariables(values map[string]string) []string {
	var found []string
	for name, value := range values {
		if LoadsCode(name, value) {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found
}

// codeLoadNames are the variables that make a program run code from outside
// the image. Their value cannot be inspected when it comes from a secret or a
// reference, so the name alone is refused there.
var codeLoadNames = map[string]bool{
	"NODE_OPTIONS": true, "JAVA_TOOL_OPTIONS": true, "_JAVA_OPTIONS": true, "JDK_JAVA_OPTIONS": true,
	"PYTHONSTARTUP": true, "LD_PRELOAD": true, "BASH_ENV": true,
}

// OpaqueCodeVariables are the code-loading names among variables whose value
// comes from a secret or a reference, sorted.
func OpaqueCodeVariables(names []string) []string {
	var found []string
	for _, name := range names {
		if codeLoadNames[name] {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found
}
