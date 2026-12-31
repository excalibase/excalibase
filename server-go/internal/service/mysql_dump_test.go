package service

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// runDumpMySQL runs the real function with a fake mysql, which answers the question with answer, and a fake mysqldump.
func runDumpMySQL(t *testing.T, limit, answer, dump string) (out string, err error) {
	t.Helper()
	bin := t.TempDir()
	for name, body := range map[string]string{"mysql": answer, "mysqldump": dump} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-c", mysqlDumpShell+`dump_mysql "$@"`, "_", limit, "2", "shop\nblog", "--socket=/s", "-uroot", "--events")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	said, err := cmd.CombinedOutput()
	return string(said), err
}

func TestAMySQLDumpNamesTheEventItCannotWrite(t *testing.T) {
	out, err := runDumpMySQL(t, "5s", `[[ "$*" == *--database=blog* ]] && printf 'blog.a\nblog.b\n'; exit 0`, "echo DUMPED")
	if err == nil || !strings.Contains(out, "blog.a, blog.b") || strings.Contains(out, "DUMPED") {
		t.Fatalf("the second database's events are named and nothing is dumped: %q %v", out, err)
	}
	if out, err = runDumpMySQL(t, "5s", "exit 0", `echo "DUMPED $*"`); err != nil || out != "DUMPED --socket=/s -uroot --events\n" {
		t.Fatalf("nothing in the way: the dump runs with its own arguments: %q %v", out, err)
	}
	if out, err = runDumpMySQL(t, "5s", "echo refused >&2; exit 1", "echo DUMPED"); err == nil || strings.Contains(out, "DUMPED") {
		t.Fatalf("a question without an answer is no yes: %q %v", out, err)
	}
}

func TestAMySQLDumpThatNeverEndsIsEnded(t *testing.T) {
	began := time.Now()
	if out, err := runDumpMySQL(t, "1s", "exit 0", "exec sleep 60"); err == nil || time.Since(began) > 20*time.Second {
		t.Fatalf("ended after %s: %q %v", time.Since(began), out, err)
	}
}

func TestEveryMySQLDumpGoesThroughTheOneFunction(t *testing.T) {
	command := regexp.MustCompile("mysqldump +[\"$-]|\"mysqldump\", *\"")
	err := filepath.WalkDir("../..", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || entry.Name() == "mysql_dump.go" {
			return err
		}
		body, err := os.ReadFile(path)
		if command.Match(body) {
			t.Errorf("%s runs mysqldump itself: use dump_mysql (mysql_dump.go)", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
