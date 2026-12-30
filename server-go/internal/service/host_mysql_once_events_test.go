package service

import (
	"os/exec"
	"strings"
	"testing"
)

// The host's dump is loaded with an earlier clock around the events a server would throw away, and around nothing
// else (EXC-1394). The lines are what mysqldump 8.4 writes.
func TestOnlyEventsThatGoOnceTheyRanAreLoadedOnAnEarlierClock(t *testing.T) {
	const definer = "/*!50106 CREATE*/ /*!50117 DEFINER=`root`@`localhost`*/ /*!50106 EVENT "
	const lure = `ON SCHEDULE AT '2020-01-01 00:00:00' ON COMPLETION NOT PRESERVE `
	for name, tc := range map[string]struct{ line, clockOf string }{
		"once":                  {definer + "`e` ON SCHEDULE AT '2026-12-29 06:22:21' ON COMPLETION NOT PRESERVE ENABLE DO SELECT 1 */ ;;", "2026-12-29 06:22:21"},
		"switched off":          {definer + "`e` ON SCHEDULE AT '2026-12-29 06:22:21' ON COMPLETION NOT PRESERVE DISABLE DO SELECT 1 */ ;;", "2026-12-29 06:22:21"},
		"odd name":              {definer + "`o``d'd; x` ON SCHEDULE AT '2026-12-29 06:22:21' ON COMPLETION NOT PRESERVE ENABLE DO SELECT 'a", "2026-12-29 06:22:21"},
		"repeats until":         {definer + "`e` ON SCHEDULE EVERY 10 SECOND STARTS '2026-01-01 00:00:00' ENDS '2026-12-29 06:22:21' ON COMPLETION NOT PRESERVE ENABLE DO SELECT 1 */ ;;", "2026-12-29 06:22:21"},
		"repeats, quoted":       {definer + "`e` ON SCHEDULE EVERY '1:30' HOUR_MINUTE STARTS '2026-01-01 00:00:00' ENDS '2026-12-29 06:22:21' ON COMPLETION NOT PRESERVE ENABLE DO SELECT 1 */ ;;", "2026-12-29 06:22:21"},
		"repeats for ever":      {definer + "`e` ON SCHEDULE EVERY 1 DAY STARTS '2026-01-01 00:00:00' ON COMPLETION NOT PRESERVE ENABLE DO SELECT 1 */ ;;", ""},
		"kept":                  {definer + "`e` ON SCHEDULE AT '2026-12-29 06:22:21' ON COMPLETION PRESERVE ENABLE DO SELECT 1 */ ;;", ""},
		"kept, lure in comment": {definer + "`e` ON SCHEDULE AT '2026-12-29 06:22:21' ON COMPLETION PRESERVE ENABLE COMMENT '" + lure + "' DO SELECT 1 */ ;;", ""},
		"lure in the name":      {definer + "`" + lure + "` ON SCHEDULE AT '2026-12-29 06:22:21' ON COMPLETION PRESERVE ENABLE DO SELECT 1 */ ;;", ""},
		"a row":                 {"INSERT INTO `t` VALUES ('" + definer + "`e` " + lure + "');", ""},
	} {
		t.Run(name, func(t *testing.T) {
			filter := exec.Command("bash", "-c", hostMySQLOnceEventsShell+"once_events_kept")
			filter.Stdin = strings.NewReader("before\n" + tc.line + "\nafter\n")
			out, err := filter.Output()
			if err != nil {
				t.Fatal(err)
			}
			want := "before\n"
			if tc.clockOf != "" {
				want += "SET TIMESTAMP = COALESCE(GREATEST(1, LEAST(UNIX_TIMESTAMP(), UNIX_TIMESTAMP('" + tc.clockOf + "' - INTERVAL 2 DAY))), 1) ;;\n"
			}
			if want += tc.line + "\nafter\n"; string(out) != want {
				t.Errorf("got %q\nwant %q", out, want)
			}
		})
	}
	reset := "/*!50003 SET time_zone             = @saved_time_zone */ ;;\n"
	filter := exec.Command("bash", "-c", hostMySQLOnceEventsShell+"once_events_kept")
	filter.Stdin = strings.NewReader(reset)
	if out, err := filter.Output(); err != nil || string(out) != "SET TIMESTAMP = DEFAULT ;;\n"+reset {
		t.Errorf("the clock after an event: %q (%v)", out, err)
	}
}
