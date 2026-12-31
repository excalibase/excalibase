//go:build integration

package postgres

import (
	"strings"
	"testing"

	"github.com/lib/pq"
)

// The only triggers a container table may carry, each as Postgres prints it followed by its function's body, so that a change
// to either is noticed.
var allowedContainerTriggers = map[string]bool{
	"CREATE TRIGGER app_forget_stopper BEFORE UPDATE OF status ON public.apps FOR EACH ROW " +
		"WHEN (((new.status <> ALL (ARRAY['PAUSING'::text, 'PAUSED'::text])) AND (new.doc ? 'stoppedBy'::text))) " +
		"EXECUTE FUNCTION app_forget_stopper() BEGIN NEW.doc := NEW.doc - 'stoppedBy'; RETURN NEW; END": true,
}

// otherContainerTriggers lists every trigger on a container table that is not allowed. database_instances has triggers of its own.
func otherContainerTriggers(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.db.QueryContext(t.Context(), `
		SELECT pg_get_triggerdef(t.oid) || ' ' || p.prosrc FROM pg_trigger t JOIN pg_proc p ON p.oid = t.tgfoid
		WHERE t.tgrelid = ANY($1::regclass[]) AND NOT t.tgisinternal ORDER BY 1`, pq.Array(ConstrainedContainerTables()))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var others []string
	for rows.Next() {
		var found string
		if err := rows.Scan(&found); err != nil {
			t.Fatal(err)
		}
		if found = strings.Join(strings.Fields(found), " "); !allowedContainerTriggers[found] {
			others = append(others, found)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return others
}

func TestTheContainerTriggerRuleStaysRedForEveryOtherTrigger(t *testing.T) {
	const onStatus = ` FOR EACH ROW WHEN (NEW.status NOT IN ('PAUSING', 'PAUSED') AND NEW.doc ? 'stoppedBy') EXECUTE FUNCTION app_forget_stopper()`
	const fill = `CREATE FUNCTION fill_it() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN NEW.container_id := 'prj-x'; RETURN NEW; END $$; `
	for name, plant := range map[string]string{
		"a mirror on apps":                    fill + `CREATE TRIGGER t4_container_id BEFORE INSERT ON apps FOR EACH ROW EXECUTE FUNCTION fill_it()`,
		"a seed on another table":             fill + `CREATE TRIGGER anything BEFORE INSERT ON sites FOR EACH ROW EXECUTE FUNCTION fill_it()`,
		"a second one with the same function": `CREATE TRIGGER app_forget_stopper_too BEFORE UPDATE OF status ON apps` + onStatus,
		"the same name on another table":      `CREATE TRIGGER app_forget_stopper BEFORE UPDATE ON app_previews FOR EACH ROW EXECUTE FUNCTION app_forget_stopper()`,
		"the same name, also on insert":       `CREATE OR REPLACE TRIGGER app_forget_stopper BEFORE INSERT ON apps FOR EACH ROW EXECUTE FUNCTION app_forget_stopper()`,
		"the same trigger, a body that fills the container": `CREATE OR REPLACE FUNCTION app_forget_stopper() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN NEW.container_id := 'prj-x'; NEW.doc := NEW.doc - 'stoppedBy'; RETURN NEW; END $$`,
	} {
		t.Run(name, func(t *testing.T) {
			store := strictStore(t)
			if others := otherContainerTriggers(t, store); len(others) != 0 {
				t.Fatalf("before anything is planted: %v", others)
			}
			mustExec(t, store, plant)
			if others := otherContainerTriggers(t, store); len(others) != 1 {
				t.Errorf("the rule must name exactly the planted one, got %d: %v", len(others), others)
			}
		})
	}
}

// Why the one trigger is allowed: the statements below change a status as a server that does not know the name does. Without the
// trigger a stop's name would outlive the stop, and a later release would leave a healthy app stopped as its owner's.
func TestAStartByAServerThatDoesNotKnowTheStopperTakesTheNameAway(t *testing.T) {
	const transition = `UPDATE apps SET status = $1, doc = jsonb_set(doc, '{status}', to_jsonb($1::text)), updated_at = now() WHERE id = 'app-1'`
	const deployed = `UPDATE apps SET status = $1, doc = jsonb_set(CASE WHEN TRUE THEN doc - 'lifecycleFailure' ELSE doc END,
		'{status}', to_jsonb($1::text)) WHERE id = 'app-1'`
	store := testStore(t)
	name := func() string { return syncString(t, store, `SELECT doc->>'stoppedBy' FROM apps WHERE id = 'app-1'`) }
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ('proj-1', 'app-1', 'app', 'RUNNING', '{}')`)
	for _, write := range []struct{ sql, status, want string }{
		{transition, "PAUSING", "owner"}, {transition, "PAUSED", "owner"},
		{transition, "RESUMING", ""}, {deployed, "ACTIVE", ""}, {deployed, "FAILED", ""},
	} {
		mustExec(t, store, `UPDATE apps SET status = 'PAUSED', doc = doc || '{"stoppedBy":"owner"}' WHERE id = 'app-1'`)
		mustExec(t, store, write.sql, write.status)
		if got := name(); got != write.want {
			t.Errorf("after a write of %s the name is %q, want %q: %s", write.status, got, write.want, write.sql)
		}
	}
}
