package duework

import (
	"context"
	"database/sql"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/ours"
)

// A copy of an hour that is broken off each time, by a silent service or in the middle of its command, is begun seven times, not
// ninety. A short step keeps its ninety.
func TestALongCopyThatIsAlwaysBrokenOffHasAnEndSoon(t *testing.T) {
	srv := httptest.NewServer(answers(500))
	defer srv.Close()
	for name, do := range map[string]doing{
		"a service of ours": func(ctx context.Context, _ *routeJob) error { return get(ctx, watched(), srv.URL) },
		"its command": func(ctx context.Context, _ *routeJob) error {
			ours.Cut(ctx, "a command in the pod")
			return errors.New("exec: unexpected EOF")
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantUncounted(t, many(t, Step{Name: "a", Limit: time.Hour, Do: do}, longExcuses))
			wantTurned(t, many(t, Step{Name: "a", Limit: time.Hour, Do: do}, longExcuses+1))
			wantUncounted(t, many(t, Step{Name: "a", Do: do}, longExcuses+1))
		})
	}
}

// The others are told once, after the end is saved, and not when it was not: the row was somebody else's, or the write failed.
// What goes wrong in the telling does not bring the job back.
func TestTheOthersAreToldOnceTheEndIsSaved(t *testing.T) {
	for name, c := range map[string]struct {
		lost   bool
		endErr error
		broken bool
		told   int
	}{
		"saved":                   {told: 1},
		"somebody else's row":     {lost: true},
		"the end was not written": {endErr: errors.New("no")},
		"the telling breaks":      {broken: true, told: 1},
	} {
		t.Run(name, func(t *testing.T) {
			told, wrote := 0, false
			route := Route{Name: "pause", Steps: []Step{{Name: "a"}},
				Ended: func(context.Context, *sql.Tx, *routeJob, bool) error { wrote = true; return nil },
				After: func(ctx context.Context, job *routeJob, undone bool) {
					told++
					if _, limited := ctx.Deadline(); !limited || !wrote || undone || job.ProjectID != "p" {
						t.Errorf("told with a limit %v, after the write %v, undone %v, of %q", limited, wrote, undone, job.ProjectID)
					}
					if c.broken {
						panic("nobody listens")
					}
				}}
			f := newJob(route)
			f.job.Done, f.endLost, f.endErr = []string{"a"}, c.lost, c.endErr
			_ = goOn(t, oneRoute(f, route), f)
			if told != c.told || f.over != (c.told == 1) || c.broken && f.back != 0 {
				t.Errorf("told %d times, over %v, put back %d times", told, f.over, f.back)
			}
		})
	}
}
