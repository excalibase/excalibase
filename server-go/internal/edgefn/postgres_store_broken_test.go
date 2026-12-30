package edgefn

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// EXC-1385: the store over one row whose document is whatever the test says.
type oneRow struct {
	doc  string
	fail error
}

func (o oneRow) Connect(context.Context) (driver.Conn, error) { return o, nil }
func (o oneRow) Driver() driver.Driver                        { return nil }
func (oneRow) Prepare(string) (driver.Stmt, error)            { return nil, errors.New("not used") }
func (oneRow) Close() error                                   { return nil }
func (oneRow) Begin() (driver.Tx, error)                      { return nil, errors.New("not used") }

func (o oneRow) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if o.fail != nil {
		return nil, o.fail
	}
	if strings.Contains(query, "SELECT id, doc,") {
		at := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
		return &oneRows{cols: []string{"id", "doc", "version", "created_at", "updated_at"},
			row: []driver.Value{"fn", []byte(o.doc), int64(7), at, at}}, nil
	}
	return &oneRows{cols: []string{"doc"}, row: []driver.Value{[]byte(o.doc)}}, nil
}

type oneRows struct {
	cols []string
	row  []driver.Value
}

func (r *oneRows) Columns() []string { return r.cols }
func (r *oneRows) Close() error      { return nil }
func (r *oneRows) Next(dest []driver.Value) error {
	if r.row == nil {
		return io.EOF
	}
	copy(dest, r.row)
	r.row = nil
	return nil
}

func TestPGStore_ADocumentThatIsNotThisFunctionIsUnreadable(t *testing.T) {
	for _, doc := range []string{`[]`, `null`, `{}`, `{"id":"other"}`, `{"id":"fn","files":1}`, `{"id":"fn","updatedAt":"soon"}`, ``,
		`{"id":"fn","projectId":"proj_a"}`, `{"id":"fn","projectId":"proj_a","files":null}`, `{"id":"fn","projectId":"proj_a","files":[]}`,
		`{"id":"fn","projectId":"proj_b","files":[{"path":"index.ts"}]}`} {
		s := NewPostgresFunctionStore(sql.OpenDB(oneRow{doc: doc}))
		fn, err := s.Get("proj_a", "fn")
		if fn != nil || !errors.Is(err, ErrUnreadableRecord) || err.Error() != ErrUnreadableRecord.Error() {
			t.Errorf("Get %q: %+v, %v", doc, fn, err)
		}
		list, err := s.List("proj_a")
		if err != nil || len(list) != 1 {
			t.Fatalf("List %q: %v, %v", doc, list, err)
		}
		if got := list[0]; !got.Broken || got.ID != "fn" || got.ProjectID != "proj_a" || got.Version != 7 || got.UpdatedAt.IsZero() || got.Files == nil {
			t.Errorf("List %q: %+v", doc, got)
		}
	}
}

func TestPGStore_AReadableDocumentIsNeverMarkedBroken(t *testing.T) {
	s := NewPostgresFunctionStore(sql.OpenDB(oneRow{doc: `{"id":"fn","projectId":"proj_a","files":[{"path":"index.ts"}],"broken":true}`}))
	fn, err := s.Get("proj_a", "fn")
	if err != nil || fn.Broken {
		t.Errorf("Get: %+v, %v", fn, err)
	}
	list, err := s.List("proj_a")
	if err != nil || len(list) != 1 || list[0].Broken {
		t.Errorf("List: %v, %v", list, err)
	}
}

func TestPGStore_AStoreThatIsAwayIsNotAnUnreadableRecord(t *testing.T) {
	away := errors.New("connection refused")
	s := NewPostgresFunctionStore(sql.OpenDB(oneRow{fail: away}))
	if _, err := s.Get("proj_a", "fn"); !errors.Is(err, away) || errors.Is(err, ErrUnreadableRecord) {
		t.Errorf("Get: %v", err)
	}
	if _, err := s.List("proj_a"); !errors.Is(err, away) || errors.Is(err, ErrUnreadableRecord) {
		t.Errorf("List: %v", err)
	}
}
