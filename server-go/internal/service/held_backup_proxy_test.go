package service

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/engineproxy"
)

func execBody(t *testing.T, cmd []string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{"Cmd": cmd, "AttachStdout": true})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestEveryHeldBackupCommandPassesTheRealEngineProxyCheck(t *testing.T) {
	instances := map[string]*domain.DatabaseInstance{
		"pg dump":      heldTestInstance(domain.ModeDocker),
		"mysql":        heldMySQLInstance(domain.ModeDocker),
		"base backup":  heldDocumentDBInstance(domain.ModeDocker),
		"pg dump k8s":  heldTestInstance(domain.ModeK8s),
		"hostile name": heldTestInstance(domain.ModeDocker),
	}
	instances["hostile name"].DatabaseName = "app'; rm -rf / #"
	for name, inst := range instances {
		t.Run(name, func(t *testing.T) {
			format, ok := heldFormatOf(inst)
			if !ok {
				t.Fatal("no held format")
			}
			cmd := format.command(inst, "ab12cd34")
			if err := engineproxy.CheckExecCommand(execBody(t, cmd), false); err != nil {
				t.Fatalf("the proxy refuses the held backup command %q: %v", cmd, err)
			}
			if len(cmd) != 3 || !strings.Contains(cmd[2], "mark=ab12cd34;") {
				t.Fatalf("the mark travels inside the script: %q", cmd)
			}
		})
	}
}

// The control for the test above: the proxy stays strict, a shell with arguments after its script is still refused.
func TestTheEngineProxyStillRefusesAShellWithExtraArguments(t *testing.T) {
	for _, shell := range []string{"sh", "bash"} {
		cmd := []string{shell, "-c", `pg_dump "$@"`, shell, "mark", "-U", "postgres"}
		if err := engineproxy.CheckExecCommand(execBody(t, cmd), false); err == nil {
			t.Fatalf("%s -c with extra arguments must stay refused", shell)
		}
	}
}

func TestAHeldShellWordIsOneWordWhateverTheValue(t *testing.T) {
	for value, want := range map[string]string{"appdb": "appdb", "": "''", "a b": "'a b'", "it's": `'it'\''s'`, "$(x)": "'$(x)'"} {
		if got := heldShellWord(value); got != want {
			t.Errorf("heldShellWord(%q) = %s, want %s", value, got, want)
		}
	}
}

// heldScriptWords reads back the words a held backup script sets with `set --`, undoing heldShellWord.
func heldScriptWords(t *testing.T, cmd []string) []string {
	t.Helper()
	script := cmd[2]
	_, rest, found := strings.Cut(script, "set --")
	if !found {
		t.Fatalf("no set -- in the script: %q", script)
	}
	var words []string
	var word strings.Builder
	inWord, quoted := false, false
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		switch {
		case quoted && c == '\'' && strings.HasPrefix(rest[i:], `'\''`):
			word.WriteByte('\'')
			i += 3
		case quoted && c == '\'':
			quoted = false
		case quoted:
			word.WriteByte(c)
		case c == '\'':
			quoted, inWord = true, true
		case c == ';':
			if inWord {
				words = append(words, word.String())
			}
			return words
		case c == ' ':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	t.Fatalf("the set -- never ends: %q", script)
	return nil
}

func TestHeldScriptWordsReadsBackWhatWasQuoted(t *testing.T) {
	cmd := heldShellCommand("sh", "", "m", nil, []string{"-d", "a b", "it's", ""}, "true")
	if got := heldScriptWords(t, cmd); !slices.Equal(got, []string{"-d", "a b", "it's", ""}) {
		t.Fatalf("words: %q", got)
	}
}
