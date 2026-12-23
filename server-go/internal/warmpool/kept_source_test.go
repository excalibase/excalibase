package warmpool

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
)

type listedSource struct {
	list ServerlessList
	err  error
}

func (l listedSource) Serverless(context.Context) (ServerlessList, error) { return l.list, l.err }

func TestKeptSourceLeavesOutOnlyAwakeDatabasesWithAReason(t *testing.T) {
	sleeping := awakeDB("asleep")
	sleeping.Asleep = true
	source := listedSource{list: ServerlessList{
		DBs:     []ServerlessDB{awakeDB("bare"), awakeDB("kept"), awakeDB("unreadable"), sleeping},
		Skipped: map[string]bool{"held-elsewhere": true},
	}}
	asked := []string{}
	kept, err := NewKeptSource(source,
		func(_ context.Context, db Database) (string, error) {
			asked = append(asked, db.ProjectID)
			switch db.ProjectID {
			case "kept", "asleep":
				return "a function", nil
			case "unreadable":
				return "", errors.New("store down")
			}
			return "", nil
		})
	if err != nil {
		t.Fatal(err)
	}
	list, err := kept.Serverless(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, db := range list.DBs {
		listed = append(listed, db.DB.ProjectID)
	}
	if !slices.Equal(listed, []string{"bare", "asleep"}) {
		t.Fatalf("listed %v", listed)
	}
	if !list.Skipped["unreadable"] || !list.Skipped["held-elsewhere"] || list.Skipped["kept"] {
		t.Fatalf("skipped %v", list.Skipped)
	}
	if slices.Contains(asked, "asleep") {
		t.Fatal("a sleeping database was asked for a reason")
	}
}

func TestKeptSourceAsksEveryRuleUntilOneHolds(t *testing.T) {
	none := func(context.Context, Database) (string, error) { return "", nil }
	second := func(context.Context, Database) (string, error) { return "a read replica", nil }
	kept, _ := NewKeptSource(listedSource{list: ServerlessList{DBs: []ServerlessDB{awakeDB("a")}}}, none, second)
	list, err := kept.Serverless(context.Background())
	if err != nil || len(list.DBs) != 0 {
		t.Fatalf("list %+v, %v", list, err)
	}
	if _, err := NewKeptSource(listedSource{}); err == nil {
		t.Fatal("no rules accepted")
	}
	broken, _ := NewKeptSource(listedSource{err: errors.New("down")}, none)
	if _, err := broken.Serverless(context.Background()); err == nil {
		t.Fatal("a source error was swallowed")
	}
}

type slotExec struct {
	out string
	err error
	cmd []string
}

func (s *slotExec) ExecInPod(_ context.Context, _, _, _ string, cmd []string) (string, error) {
	s.cmd = cmd
	return s.out, s.err
}

func TestReplicationReaderRule(t *testing.T) {
	for name, tc := range map[string]struct {
		out, want string
		err       error
		fails     bool
	}{
		"none":       {out: "0\n"},
		"a reader":   {out: "2\n", want: ReasonReplicationReader},
		"unreadable": {out: "psql: oops", fails: true},
		"exec down":  {err: errors.New("down"), fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			exec := &slotExec{out: tc.out, err: tc.err}
			got, err := ReplicationReaderRule(exec)(context.Background(), testDatabase())
			if (err != nil) != tc.fails || got != tc.want {
				t.Fatalf("got %q, %v", got, err)
			}
			query := strings.Join(exec.cmd, " ")
			if !strings.Contains(query, "slot_type = 'logical'") || !strings.Contains(query, "'cdc_watcher', '"+config.DocumentDBWatcherSlot+"'") {
				t.Fatalf("query %s", query)
			}
		})
	}
}
