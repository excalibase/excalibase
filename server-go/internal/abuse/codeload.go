package abuse

import (
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"slices"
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

// writablePaths are where any process, or a download, can put a file.
// The app's disk mount paths are added per app: a disk is as writable as /tmp.
var writablePaths = []string{"/tmp", "/var/tmp", "/var/run", "/var/cache", "/run", "/dev/shm", "/proc"}

var schemePrefix = regexp.MustCompile(`^[a-z][a-z0-9+.-]*:`)

// nodeCodeFlags are the Node.js options that load a module before the program runs. Node reads
// "_" and "-" alike in a flag name and drops double quotes anywhere in NODE_OPTIONS.
var nodeCodeFlags = map[string]bool{"--import": true, "--require": true, "-r": true, "--loader": true, "--experimental-loader": true, "--openssl-config": true, "--env-file": true, "--env-file-if-exists": true}

// The variables the content rules read, by the kind of value they hold.
var (
	nodeOptionVars = map[string]bool{"NODE_OPTIONS": true}
	javaOptionVars = map[string]bool{"JAVA_TOOL_OPTIONS": true, "JDK_JAVA_OPTIONS": true, "_JAVA_OPTIONS": true, "JAVA_OPTS": true, "CATALINA_OPTS": true}
	// locationVars hold file names or lists of them that a runtime loads code from.
	locationVars = map[string]bool{
		"PYTHONSTARTUP": true, "LD_PRELOAD": true, "BASH_ENV": true, "LD_AUDIT": true, "LD_LIBRARY_PATH": true,
		"PYTHONPATH": true, "PYTHONHOME": true, "NODE_PATH": true, "RUBYLIB": true, "PERL5LIB": true,
		"DOTNET_STARTUP_HOOKS": true, "CORECLR_PROFILER_PATH": true, "OPENSSL_CONF": true, "GCONV_PATH": true, "PHP_INI_SCAN_DIR": true,
	}
	otherCodeVars = map[string]bool{"PERL5OPT": true, "RUBYOPT": true, "PYTHONWARNINGS": true}
)

// writableSet is every path prefix an outside file can sit under: the fixed list and the app's disk mounts.
func writableSet(mounts []string) []string {
	set := slices.Clone(writablePaths)
	for _, mount := range mounts {
		if cleaned := path.Clean(strings.ToLower(strings.TrimSpace(mount))); cleaned != "." && cleaned != "/" {
			set = append(set, cleaned)
		}
	}
	return set
}

func untrustedPath(location string, writable []string) bool {
	if len(writable) > len(writablePaths) && location != "" && !path.IsAbs(location) {
		return true // with a disk, a path from the working directory may be a file on it
	}
	cleaned := path.Clean(location)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return true
	}
	for _, prefix := range writable {
		if cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/") {
			return true
		}
	}
	return false
}

// untrustedLocation says whether a location is inline, remote, expanded from a
// variable, or a writable path. Any URL scheme counts; "file:" is read as a path.
func untrustedLocation(location string, writable []string) bool {
	location = strings.ToLower(strings.TrimSpace(location))
	if strings.ContainsAny(location, "$`\\") {
		return true
	}
	if rest, isFile := strings.CutPrefix(location, "file:"); isFile {
		rest = strings.TrimPrefix(rest, "//localhost")
		return strings.Contains(rest, "%") || untrustedPath(rest, writable)
	}
	return schemePrefix.MatchString(location) || untrustedPath(location, writable)
}

func dropQuotes(value string) string {
	return strings.NewReplacer(`"`, "", `'`, "").Replace(value)
}

// LoadsCode says whether setting the variable to the value makes a program
// run code from outside the image: Node, JVM, Perl, Ruby and Python options,
// preloaded libraries and startup files. Names are case sensitive, as they are
// in the process environment.
func LoadsCode(name, value string) bool { return loadsCode(name, value, writableSet(nil)) }

func loadsCode(name, value string, writable []string) bool {
	// k8s expands $(VAR) in a literal and docker does not, and shells expand more: a guarded value carries none of it.
	if isCodeLoadName(name) && strings.ContainsAny(value, "$`") {
		return true
	}
	switch {
	case nodeOptionVars[name]:
		// inside quotes Node reads a backslash as an escape, so "--im\\port" is --import
		return strings.Contains(value, "\\") || optionsLoadCode(strings.Fields(dropQuotes(value)), true, true, writable)
	case javaOptionVars[name]:
		// catalina.sh and other launchers pass these through a shell
		return strings.ContainsAny(value, ";|&\\") || optionsLoadCode(strings.Fields(dropQuotes(value)), false, true, writable)
	case locationVars[name]:
		return locationListLoadsCode(value, writable)
	case springFamily(name) != "":
		return springFamilyLoadsCode(springFamily(name), value, writable)
	case name == "PERL5OPT":
		return perlOptionsLoadCode(value)
	case name == "RUBYOPT":
		return rubyOptionsLoadCode(value)
	case name == "PYTHONWARNINGS":
		return pythonWarningsLoadCode(value)
	}
	return false
}

// CommandLoadsCode says whether a command line, an app's args or its pre-deploy
// command, carries a loader or agent flag that points outside the image.
// Only loader flags are read: a shell command line is not parsed.
func CommandLoadsCode(args []string) bool {
	return commandLoadsCode(args, nil, nil, writableSet(nil))
}

// commandLoadsCode reads the command as the runtime will run it: Kubernetes and Docker both
// replace $(NAME) with the container's variable of that name before the process starts.
// A name whose value is a secret or a reference cannot be read, so it is refused.
func commandLoadsCode(args []string, env map[string]string, opaque, writable []string) bool {
	args, opaqueUsed := expandEnvRefs(args, env, opaque)
	if opaqueUsed {
		return true
	}
	tokens := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") && strings.Contains(arg, `\`) {
			return true // a flag spelled with an escape is read differently by the runtime than by us
		}
		tokens = append(tokens, dropQuotes(arg))
	}
	return optionsLoadCode(tokens, true, false, writable) || optionsLoadCode(tokens, false, false, writable)
}

// optionsLoadCode reads Node flags (node) or JVM flags (not node) from a token list.
func optionsLoadCode(tokens []string, node, strict bool, writable []string) bool {
	for i, token := range tokens {
		if node && nodeFlagLoadsCode(tokens, i, strict, writable) {
			return true
		}
		if !node && javaFlagLoadsCode(token, writable) {
			return true
		}
	}
	return false
}

func nodeFlagLoadsCode(tokens []string, at int, strict bool, writable []string) bool {
	flag, argument, joined := strings.Cut(strings.ToLower(tokens[at]), "=")
	flag = strings.ReplaceAll(flag, "_", "-")
	if strings.HasPrefix(flag, "--inspect") || strings.HasPrefix(flag, "--debug") {
		return true
	}
	if !nodeCodeFlags[flag] {
		return false
	}
	if !joined && at+1 < len(tokens) {
		argument = strings.ToLower(tokens[at+1])
	}
	if flag == "-r" && !joined && !strict {
		// a bare -r is also a common flag of other programs: only a URL or an expansion counts
		return strings.ContainsAny(argument, "$`") || schemePrefix.MatchString(argument)
	}
	if nodeModuleFlags[flag] && isBareModule(argument) {
		return false // resolved from node_modules in the image, not from the working directory
	}
	return untrustedLocation(argument, writable)
}

var nodeModuleFlags = map[string]bool{"--import": true, "--require": true, "-r": true, "--loader": true, "--experimental-loader": true}

func isBareModule(argument string) bool {
	return argument != "" && !strings.HasPrefix(argument, ".") && !strings.HasPrefix(argument, "/") &&
		!slices.Contains(strings.Split(argument, "/"), "..") && !schemePrefix.MatchString(argument) && !strings.ContainsAny(argument, "$`\\")
}

func javaFlagLoadsCode(token string, writable []string) bool {
	lower := strings.ToLower(token)
	if handled, loads := javaPropertyLoadsCode(lower, writable); handled {
		return loads
	}
	if rest, found := cutJavaPathFlag(lower); found {
		return untrustedLocation(rest, writable)
	}
	for _, flag := range []string{"-agentlib:", "-xrunjdwp", "-xbootclasspath", "-xx:onerror", "-xx:onoutofmemoryerror", "-xx:vmoptionsfile", "-xx:flags="} {
		if strings.HasPrefix(lower, flag) {
			return true
		}
	}
	return false
}

// locationListLoadsCode reads a value that names files, alone or as a list
// separated by ":" or blanks.
func locationListLoadsCode(value string, writable []string) bool {
	lower := strings.ToLower(strings.TrimSpace(value))
	if strings.ContainsAny(lower, "$`\\") || strings.Contains(lower, "://") || schemePrefix.MatchString(lower) && !strings.HasPrefix(lower, "/") {
		return true
	}
	if len(writable) > len(writablePaths) && hasEmptyEntry(lower) {
		return true // an empty entry in a path list means the working directory
	}
	for _, entry := range strings.FieldsFunc(lower, func(r rune) bool { return r == ':' || r == ' ' || r == '\t' || r == ';' }) {
		if untrustedPath(entry, writable) {
			return true
		}
	}
	return false
}

func perlOptionsLoadCode(value string) bool {
	if strings.Contains(value, ";") {
		return true
	}
	for _, token := range strings.Fields(value) {
		if len(token) > 1 && strings.ContainsRune("MmdDI", rune(token[1])) {
			return true
		}
	}
	return false
}

func rubyOptionsLoadCode(value string) bool {
	for _, token := range strings.Fields(value) {
		if len(token) > 1 && token[0] == '-' && strings.ContainsRune("rIexC", rune(token[1])) {
			return true
		}
	}
	return false
}

var plainWarningCategory = regexp.MustCompile(`^[A-Za-z]*$`)

// pythonWarningsLoadCode refuses a warning category that names a module, which Python imports.
func pythonWarningsLoadCode(value string) bool {
	for _, filter := range strings.Split(value, ",") {
		parts := strings.Split(filter, ":")
		if len(parts) >= 3 && !plainWarningCategory.MatchString(strings.TrimSpace(parts[2])) {
			return true
		}
	}
	return false
}

// CodeLoadVariables are the variables of an environment that load outside code, sorted.
func CodeLoadVariables(values map[string]string) []string {
	return codeLoadVariables(values, writableSet(nil))
}

func codeLoadVariables(values map[string]string, writable []string) []string {
	var found []string
	for name, value := range values {
		if loadsCode(name, value, writable) {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found
}

func isCodeLoadName(name string) bool {
	return nodeOptionVars[name] || javaOptionVars[name] || locationVars[name] || springFamily(name) != "" || otherCodeVars[name]
}

// OpaqueCodeVariables are the code-loading names among variables whose value
// comes from a secret or a reference, which cannot be inspected; sorted.
func OpaqueCodeVariables(names []string) []string {
	var found []string
	for _, name := range names {
		if isCodeLoadName(name) {
			found = append(found, name)
		}
	}
	sort.Strings(found)
	return found
}

// envRef matches Kubernetes' $(NAME) and the "$$" that escapes it.
var envRef = regexp.MustCompile(`\$\$|\$\(([^)]*)\)`)

// expandEnvRefs replaces each $(NAME) with the literal value of that variable. It reports true when
// an argument names a secret or a reference in a place its unknown value could become a flag,
// or a variable whose value refers to another variable.
// Names the app does not define stay as written, as they do at runtime.
func expandEnvRefs(args []string, env map[string]string, opaque []string) ([]string, bool) {
	opaqueUsed := false
	expanded := make([]string, len(args))
	for i, arg := range args {
		if !opaqueUsed && opaqueRefCanBeAFlag(args, i, opaque) {
			opaqueUsed = true
		}
		expanded[i] = envRef.ReplaceAllStringFunc(arg, func(match string) string {
			value, known := env[match[2:max(2, len(match)-1)]]
			if !known || match == "$$" {
				return match
			}
			// Kubernetes expands a value that names an earlier variable too; that chain is not followed here.
			if strings.Contains(value, "$(") {
				opaqueUsed = true
			}
			return value
		})
	}
	return expanded, opaqueUsed
}

// opaqueRefCanBeAFlag says whether args[at] holds a secret or reference where its value could
// start or complete a flag. Allowed: a value after "--flag=", and a whole-token value after a
// flag when the list is itself a flag list for the image's entrypoint (--requirepass $(PASSWORD)).
func opaqueRefCanBeAFlag(args []string, at int, opaque []string) bool {
	arg := args[at]
	for _, ref := range envRef.FindAllStringSubmatchIndex(arg, -1) {
		if ref[2] < 0 || !slices.Contains(opaque, arg[ref[2]:ref[3]]) {
			continue
		}
		if strings.HasPrefix(arg, "-") && strings.Contains(arg[:ref[0]], "=") {
			continue
		}
		if !isFlagValueToken(args, at, ref[1] == len(arg) && ref[0] == 0) {
			return true
		}
	}
	return false
}

// isFlagValueToken is true for a whole-token value that follows a "--flag" in a list that starts with flags.
func isFlagValueToken(args []string, at int, wholeToken bool) bool {
	if !wholeToken || at == 0 {
		return false
	}
	previous := args[at-1]
	return strings.HasPrefix(previous, "-") && !strings.Contains(previous, "=") && strings.HasPrefix(args[0], "-")
}

var javaPathFlags = []string{"-javaagent:", "-agentpath:"}

func cutJavaPathFlag(lower string) (string, bool) {
	for _, flag := range javaPathFlags {
		if rest, found := strings.CutPrefix(lower, flag); found {
			return rest, true
		}
	}
	return "", false
}

// javaPropertyLoadsCode reads a "-Dname=value" or "--name=value" token whose property is one of the
// Spring or logging settings. Spring compares names ignoring case, dashes and dots, so the same is done here.
func javaPropertyLoadsCode(lower string, writable []string) (handled, loads bool) {
	property, value, hasValue := strings.Cut(lower, "=")
	switch {
	case strings.HasPrefix(property, "--"):
		property = property[2:]
	case strings.HasPrefix(property, "-d"):
		property = property[2:]
	default:
		return false, false
	}
	switch squashName(property) {
	case "springapplicationjson":
		return true, true // inline settings can name any config or logging location; use a file in the image
	case "springconfiglocation", "springconfigimport", "springconfigadditionallocation":
		return true, hasValue && springLocationLoadsCode(value, writable)
	case "loggingconfig", "logbackconfigurationfile", "log4jconfigurationfile", "log4j2configurationfile":
		return true, hasValue && springLocationLoadsCode(value, writable)
	}
	return false, false
}

// squashName lower-cases a name and drops "-", "_" and ".".
func squashName(name string) string {
	return strings.ToLower(strings.NewReplacer("-", "", "_", "", ".", "").Replace(name))
}

// springLocationLoadsCode reads a Spring config location list. classpath: is the image's;
// file: and bare paths are read as paths; any other scheme is a remote source.
func springLocationLoadsCode(value string, writable []string) bool {
	for _, entry := range strings.FieldsFunc(strings.ToLower(value), func(r rune) bool { return r == ',' || r == ';' }) {
		entry = strings.TrimPrefix(strings.TrimSpace(entry), "optional:")
		if strings.HasPrefix(entry, "classpath:") {
			continue
		}
		if untrustedLocation(entry, writable) {
			return true
		}
	}
	return false
}

// springFamily names the settings Spring and the logging libraries read from the environment.
// Spring ignores case, dashes, dots and underscores in these names, so the name is squashed.
func springFamily(name string) string {
	switch squashName(name) {
	case "springconfiglocation", "springconfigimport", "springconfigadditionallocation":
		return "spring"
	case "springapplicationjson":
		return "json"
	case "loggingconfig", "log4jconfigurationfile", "log4j2configurationfile":
		return "location"
	}
	return ""
}

func springFamilyLoadsCode(kind, value string, writable []string) bool {
	if kind == "json" {
		return springJSONLoadsCode(value)
	}
	return springLocationLoadsCode(value, writable)
}

// springJSONLoadsCode refuses inline Spring settings that name a config or logging location,
// however the key is nested or escaped. A value that is not JSON is refused.
func springJSONLoadsCode(value string) bool {
	var settings map[string]any
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return true
	}
	return jsonKeysName(settings, "")
}

func jsonKeysName(node map[string]any, prefix string) bool {
	for key, child := range node {
		full := strings.NewReplacer("-", "", "[", ".", "]", ".").Replace(strings.ToLower(prefix + key))
		if strings.HasPrefix(full, "spring.config") || strings.HasPrefix(full, "logging.config") {
			return true
		}
		if nested, isMap := child.(map[string]any); isMap && jsonKeysName(nested, full+".") {
			return true
		}
	}
	return false
}

// hasEmptyEntry says whether a ":" or ";" separated list has a blank entry, which a loader reads as the working directory.
func hasEmptyEntry(list string) bool {
	if strings.TrimSpace(list) == "" {
		return false
	}
	for _, entry := range strings.FieldsFunc(list, func(r rune) bool { return r == ':' || r == ';' }) {
		if strings.TrimSpace(entry) == "" {
			return true
		}
	}
	return strings.ContainsAny(list[:1]+list[len(list)-1:], ":;") || strings.Contains(list, "::") || strings.Contains(list, ";;")
}
