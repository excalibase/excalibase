package banner

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type memoryStore struct {
	mu      sync.Mutex
	rows    []Notice
	reads   int
	readErr error
}

func (m *memoryStore) Publish(_ context.Context, n Notice, now time.Time) (Notice, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.rows {
		if m.rows[i].openAt(now) {
			m.rows[i].EndsAt = now
		}
	}
	m.rows = append(m.rows, n)
	return n, nil
}

func (m *memoryStore) End(_ context.Context, id string, now time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.rows {
		if m.rows[i].ID == id && m.rows[i].EndsAt.After(now) {
			m.rows[i].EndsAt = now
			return true, nil
		}
	}
	return false, nil
}

func (m *memoryStore) Active(_ context.Context, now time.Time) (*Notice, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if m.readErr != nil {
		return nil, m.readErr
	}
	for _, row := range m.rows {
		if row.activeAt(now) {
			found := row
			return &found, nil
		}
	}
	return nil, nil
}

func (m *memoryStore) Recent(context.Context, int) ([]Notice, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Notice(nil), m.rows...), nil
}

type memoryAudit struct{ entries []*domain.AuditEntry }

func (a *memoryAudit) LogAudit(_ context.Context, entry *domain.AuditEntry) error {
	a.entries = append(a.entries, entry)
	return nil
}

var base = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func newService(t *testing.T) (*Service, *memoryStore, *memoryAudit, *time.Time) {
	t.Helper()
	store, audit, clock := &memoryStore{}, &memoryAudit{}, base
	svc := NewService(store, audit)
	svc.now = func() time.Time { return clock }
	return svc, store, audit, &clock
}

func validInput() Input {
	return Input{Text: "Stock nginx images crash until 1.8.1 ships", Level: LevelIncident, Link: "https://status.example.com/1", EndsAt: base.Add(2 * time.Hour)}
}

var admin = Actor{ID: "admin-1", IP: "203.0.113.9"}

func TestCreateRejectsWhatTheBoundaryForbids(t *testing.T) {
	cases := map[string]func(*Input){
		"empty text":      func(in *Input) { in.Text = "   " },
		"text too long":   func(in *Input) { in.Text = strings.Repeat("a", MaxTextLength+1) },
		"control chars":   func(in *Input) { in.Text = "line\none" },
		"unknown level":   func(in *Input) { in.Level = "critical" },
		"http link":       func(in *Input) { in.Link = "http://example.com" },
		"javascript link": func(in *Input) { in.Link = "javascript:alert(1)" },
		"userinfo link":   func(in *Input) { in.Link = "https://user:pw@example.com" },
		"upper scheme":    func(in *Input) { in.Link = "HTTPS://example.com" },
		"zero width link": func(in *Input) { in.Link = "https://exa\u200bmple.com" },
		"bidi text":       func(in *Input) { in.Text = "abc\u202edef" },
		"idn host":        func(in *Input) { in.Link = "https://exämple.com" },
		"hostless link":   func(in *Input) { in.Link = "https:///path" },
		"long link":       func(in *Input) { in.Link = "https://example.com/" + strings.Repeat("a", MaxLinkLength) },
		"no end":          func(in *Input) { in.EndsAt = time.Time{} },
		"end in the past": func(in *Input) { in.EndsAt = base.Add(-time.Minute) },
		"end before start": func(in *Input) {
			in.StartsAt = base.Add(time.Hour)
			in.EndsAt = base.Add(30 * time.Minute)
		},
		"end equals start": func(in *Input) {
			in.StartsAt = base.Add(time.Hour)
			in.EndsAt = in.StartsAt
		},
		"runs too long": func(in *Input) { in.EndsAt = base.Add(MaxDuration + time.Hour) },
		"starts far out": func(in *Input) {
			in.StartsAt = base.Add(MaxLead + time.Hour)
			in.EndsAt = in.StartsAt.Add(time.Hour)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			svc, store, audit, _ := newService(t)
			in := validInput()
			mutate(&in)
			_, err := svc.Create(context.Background(), admin, in)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("want ErrInvalid, got %v", err)
			}
			if len(store.rows) != 0 || len(audit.entries) != 0 {
				t.Fatal("a refused notice must leave no row and no audit entry")
			}
		})
	}
}

func TestCreateStoresTrimmedNoticeAndAudits(t *testing.T) {
	svc, store, audit, _ := newService(t)
	in := validInput()
	in.Text = "  " + in.Text + "  "
	got, err := svc.Create(context.Background(), admin, in)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == "" || got.Text != validInput().Text || got.CreatedBy != "admin-1" || !got.StartsAt.Equal(base) {
		t.Fatalf("unexpected notice %+v", got)
	}
	if len(store.rows) != 1 || len(audit.entries) != 1 {
		t.Fatalf("rows=%d audit=%d", len(store.rows), len(audit.entries))
	}
	entry := audit.entries[0]
	if entry.Action != "notice.create" || entry.Resource != "notice" || entry.ResourceID != got.ID || entry.UserID != "admin-1" || entry.IPAddress != "203.0.113.9" {
		t.Fatalf("audit entry %+v", entry)
	}
}

func TestANewNoticeReplacesTheActiveOne(t *testing.T) {
	svc, _, _, _ := newService(t)
	first, _ := svc.Create(context.Background(), admin, validInput())
	second := validInput()
	second.Text = "Maintenance tonight"
	second.Level = LevelInfo
	made, err := svc.Create(context.Background(), admin, second)
	if err != nil {
		t.Fatal(err)
	}
	active, err := svc.Active(context.Background())
	if err != nil || active == nil || active.ID != made.ID || active.ID == first.ID {
		t.Fatalf("active=%+v err=%v", active, err)
	}
}

func TestActiveIsCachedAndInvalidatedByWrites(t *testing.T) {
	svc, store, _, clock := newService(t)
	ctx := context.Background()
	if got, _ := svc.Active(ctx); got != nil {
		t.Fatal("no notice yet")
	}
	for range 5 {
		_, _ = svc.Active(ctx)
	}
	if store.reads != 1 {
		t.Fatalf("reads hit the store %d times, want 1", store.reads)
	}
	made, _ := svc.Create(ctx, admin, validInput())
	if got, _ := svc.Active(ctx); got == nil || got.ID != made.ID {
		t.Fatal("a create must show at once on this replica")
	}
	*clock = clock.Add(CacheTTL + time.Second)
	_, _ = svc.Active(ctx)
	if store.reads != 3 {
		t.Fatalf("the cache must refresh after its ttl, reads=%d", store.reads)
	}
}

func TestActiveStopsAtExpiryEvenInsideTheCacheWindow(t *testing.T) {
	svc, _, _, clock := newService(t)
	ctx := context.Background()
	in := validInput()
	in.EndsAt = base.Add(3 * time.Second)
	if _, err := svc.Create(ctx, admin, in); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Active(ctx); got == nil {
		t.Fatal("should be active")
	}
	*clock = base.Add(4 * time.Second)
	if got, _ := svc.Active(ctx); got != nil {
		t.Fatal("an expired notice must not be served from the cache")
	}
}

func TestScheduledNoticeIsNotActiveBeforeItsStart(t *testing.T) {
	svc, _, _, _ := newService(t)
	in := validInput()
	in.StartsAt = base.Add(time.Hour)
	in.EndsAt = base.Add(2 * time.Hour)
	if _, err := svc.Create(context.Background(), admin, in); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Active(context.Background()); got != nil {
		t.Fatal("not started yet")
	}
}

func TestEndStopsTheNoticeAndAudits(t *testing.T) {
	svc, _, audit, _ := newService(t)
	ctx := context.Background()
	made, _ := svc.Create(ctx, admin, validInput())
	if err := svc.End(ctx, admin, made.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.Active(ctx); got != nil {
		t.Fatal("ended notice must disappear at once")
	}
	if len(audit.entries) != 2 || audit.entries[1].Action != "notice.end" || audit.entries[1].ResourceID != made.ID {
		t.Fatalf("audit %+v", audit.entries)
	}
	if err := svc.End(ctx, admin, made.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ending twice: want ErrNotFound, got %v", err)
	}
	if err := svc.End(ctx, admin, "  "); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blank id: want ErrInvalid, got %v", err)
	}
}

func TestActiveReportsStoreFailure(t *testing.T) {
	svc, store, _, _ := newService(t)
	store.readErr = errors.New("db down")
	if _, err := svc.Active(context.Background()); err == nil {
		t.Fatal("a store failure must not read as no notice")
	}
}

func TestPublicViewCarriesNoInternalFields(t *testing.T) {
	view := validNotice().Public()
	if view.ID == "" || view.Text == "" || view.Level == "" || view.Link == "" || view.EndsAt.IsZero() {
		t.Fatalf("view %+v", view)
	}
}

func validNotice() Notice {
	return Notice{ID: "n1", Text: "t", Level: LevelInfo, Link: "https://x.test", StartsAt: base, EndsAt: base.Add(time.Hour), CreatedBy: "secret-user", CreatedAt: base}
}
