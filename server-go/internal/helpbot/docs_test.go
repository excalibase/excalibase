package helpbot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ratelimit"
)

func sectionsOf(n int) []Section {
	out := make([]Section, n)
	for i := range out {
		out[i] = Section{Title: "Backup", URL: docsURL + "/b/", Text: "restore a backup"}
	}
	return out
}

// scriptedDocs answers each read with the next result.
type scriptedDocs struct {
	results []struct {
		n   int
		err error
	}
	reads int
}

func (s *scriptedDocs) then(n int, err error) *scriptedDocs {
	s.results = append(s.results, struct {
		n   int
		err error
	}{n, err})
	return s
}

func (s *scriptedDocs) read(context.Context) ([]Section, error) {
	next := s.results[min(s.reads, len(s.results)-1)]
	s.reads++
	return sectionsOf(next.n), next.err
}

func docsBot(t *testing.T, source DocsSource) *Bot {
	t.Helper()
	cfg := testConfig("http://127.0.0.1:1")
	cfg.Docs, cfg.MinSections = source, 10
	bot, err := New(cfg, ratelimit.NewMemory())
	if err != nil {
		t.Fatal(err)
	}
	return bot
}

func (b *Bot) copySize() int {
	if idx := b.docs.Load(); idx != nil {
		return len(idx.entries)
	}
	return 0
}

func TestRefreshDocsKeepsTheLastGoodCopy(t *testing.T) {
	down := errors.New("site down")
	source := (&scriptedDocs{}).then(0, down).then(9, nil).then(40, nil).then(0, down).then(19, nil).then(20, nil)
	bot := docsBot(t, source.read)
	for i, want := range []struct {
		ok   bool
		size int
	}{{false, 0}, {false, 0}, {true, 40}, {false, 40}, {false, 40}, {true, 20}} {
		err := bot.RefreshDocs(context.Background())
		if (err == nil) != want.ok || bot.copySize() != want.size {
			t.Fatalf("read %d: err %v, %d sections, want ok=%t size %d", i+1, err, bot.copySize(), want.ok, want.size)
		}
	}
}

func TestAskWithoutDocsSpendsNothing(t *testing.T) {
	bot := docsBot(t, (&scriptedDocs{}).then(0, errors.New("site down")).read)
	for range testConfig("").PerUserPerDay + 1 {
		if _, err := bot.Ask(context.Background(), alice, testQuestion); !errors.Is(err, ErrNoDocs) {
			t.Fatalf("got %v, want ErrNoDocs", err)
		}
	}
}

func TestKeepDocsFreshRetriesSlowlyAndReadsOnceADay(t *testing.T) {
	source := &scriptedDocs{}
	for range 9 {
		source.then(0, errors.New("site down"))
	}
	bot := docsBot(t, source.then(20, nil).then(0, errors.New("site down")).read)
	var waits []time.Duration
	bot.wait = func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return len(waits) <= 11
	}
	bot.KeepDocsFresh(context.Background())
	if len(waits) != 12 || source.reads != 11 {
		t.Fatalf("%d waits, %d reads", len(waits), source.reads)
	}
	if waits[0] >= startSpread {
		t.Errorf("first wait %v", waits[0])
	}
	for i, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60, 60} {
		if waits[i+1] != want*time.Minute {
			t.Errorf("retry %d waited %v, want %v", i+1, waits[i+1], want*time.Minute)
		}
	}
	if day := waits[10]; day < 24*time.Hour || day >= 24*time.Hour+docsSpread {
		t.Errorf("after a good read it waited %v", day)
	}
	if waits[11] != time.Minute {
		t.Errorf("the next failure waited %v", waits[11])
	}
}

func TestKeepDocsFreshReadsNothingOnceStopped(t *testing.T) {
	source := (&scriptedDocs{}).then(20, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	docsBot(t, source.read).KeepDocsFresh(ctx)
	if source.reads != 0 {
		t.Fatalf("%d reads", source.reads)
	}
}

func TestNewNeedsADocsSourceWithAKey(t *testing.T) {
	cfg := testConfig("")
	cfg.Docs = nil
	if _, err := New(cfg, ratelimit.NewMemory()); err == nil {
		t.Fatal("accepted a bot with no docs source")
	}
}
