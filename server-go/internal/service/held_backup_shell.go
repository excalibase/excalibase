package service

import (
	"regexp"
	"strings"
)

// The engine proxy admits a shell only as `sh -c <script>` or `bash -c <script>`, nothing after the script. So a
// held backup carries its completion mark and every value inside the one script, each as a single quoted word, and
// the script body stays constant.

var heldPlainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

// heldShellWord quotes a value as one shell word, whatever it holds.
func heldShellWord(value string) string {
	if heldPlainWord.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// heldShellCommand is `<shell> -c` over a script that sets the mark and the positional arguments, then runs body.
// preamble runs first (shell options); extraSets are assignments made before the arguments are set.
func heldShellCommand(shell, preamble, mark string, extraSets []string, args []string, body string) []string {
	var script strings.Builder
	script.WriteString(preamble)
	script.WriteString("mark=" + heldShellWord(mark) + "; ")
	for _, assignment := range extraSets {
		script.WriteString(assignment + "; ")
	}
	script.WriteString("set --")
	for _, arg := range args {
		script.WriteString(" " + heldShellWord(arg))
	}
	script.WriteString("; " + body)
	return []string{shell, "-c", script.String()}
}
