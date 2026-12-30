//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/emailhash"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An answer that stops in the middle is an error, never a shorter list (EXC-1412).

// dropAfter closes every socket once the server has sent left more bytes, as a server that restarts does.
func dropAfter(p *quietProxy, left int) {
	p.set(false, left)
	go func() {
		for {
			p.mu.Lock()
			if p.quiet {
				for _, c := range p.conns {
					_ = c.Close()
				}
				p.quiet, p.left = false, -1
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
			time.Sleep(time.Millisecond)
		}
	}()
}

func seed(t *testing.T, s *Store, statements ...string) {
	t.Helper()
	conn, err := s.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// No foreign keys while seeding: only the rows that are listed matter.
	for _, q := range append([]string{`SET session_replication_role = replica`}, append(statements, `SET session_replication_role = origin`)...) {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

const seedObjects = `INSERT INTO storage_objects (id, bucket_id, key, size, mime_type, etag, owner_id)
	SELECT 'o' || i, 'b1', 'k' || lpad(i::text, 6, '0'), 1, repeat('m', 200), '', '' FROM generate_series(1, 900) i`

func TestAListCutInTheMiddleOfItsRowsIsAnError(t *testing.T) {
	store, proxy := proxiedStore(t)
	ctx := context.Background()
	lists := []struct {
		name string
		read func() (int, error)
	}{
		{"objects of a bucket", func() (int, error) { l, _, err := store.ListObjects(ctx, "b1", "", 1000, ""); return len(l), err }},
		{"every org", func() (int, error) { l, err := store.FindAllOrgs(ctx); return len(l), err }},
		{"members of an org", func() (int, error) { l, err := store.ListOrgMembers(ctx, "o1"); return len(l), err }},
		{"members of a project", func() (int, error) { l, err := store.ListProjectMembers(ctx, "p1"); return len(l), err }},
	}
	for _, c := range lists {
		if n, err := c.read(); n != 0 || err != nil {
			t.Fatalf("%s, none yet: %d rows, %v", c.name, n, err)
		}
	}
	seed(t, store,
		`INSERT INTO storage_buckets (id, project_id, name) VALUES ('b1', 'p1', 'b')`,
		seedObjects,
		`INSERT INTO users (id, username, email, password_hash) SELECT 'u' || i, 'n' || i, 'n' || i || '@x', 'x' FROM generate_series(1, 900) i`,
		`INSERT INTO org_members (org_id, user_id, role) SELECT 'o1', 'u' || i, 'viewer' FROM generate_series(1, 900) i`,
		`ALTER TABLE project_members ALTER COLUMN container_id DROP NOT NULL`,
		`INSERT INTO project_members (project_id, org_id, user_id, role) SELECT 'p1', 'o1', 'u' || i, 'viewer' FROM generate_series(1, 900) i`,
		`INSERT INTO orgs (id, name, slug, tier, owner_id) SELECT 'o' || i, repeat('n', 200), 's' || i, 'FREE', 'u1' FROM generate_series(1, 900) i`,
	)
	for _, c := range lists {
		t.Run(c.name, func(t *testing.T) { cutInTheMiddle(t, proxy, c.read) })
	}
}

// cutInTheMiddle reads the whole list of 900, then has its answer dropped and silenced part of the way through.
func cutInTheMiddle(t *testing.T, proxy *quietProxy, read func() (int, error)) {
	t.Helper()
	whole, err := read()
	if err != nil || whole != 900 {
		t.Fatalf("whole list: %d rows, %v", whole, err)
	}
	defer proxy.set(false, -1)
	// A server that goes away: the sockets close under the rows.
	dropAfter(proxy, 20000)
	if got, err := read(); err == nil || got != 0 {
		t.Fatalf("dropped: %d of %d rows answered with %v", got, whole, err)
	}
	proxy.set(false, -1)
	if _, err := read(); err != nil {
		t.Fatalf("after the drop: %v", err)
	}
	// A server that goes silent with its sockets open.
	proxy.set(false, 20000)
	var got int
	err = ended(t, answerWithin, func() (e error) { got, e = read(); return e })
	if t.Failed() {
		return
	}
	if !storage.IsUnavailable(err) {
		t.Fatalf("%d of %d rows answered with %v", got, whole, err)
	}
	if got != 0 {
		t.Errorf("%d rows handed out beside the error", got)
	}
}

// The two reads of the pass that hashes addresses: a server that goes away in
// the middle of the rows fails the step, it does not end it.
func TestAHashingReadCutInTheMiddleFailsItsStep(t *testing.T) {
	store, proxy := proxiedStore(t)
	hasher, err := emailhash.New("0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	store.SetEmailHasher(hasher)
	seed(t, store,
		`INSERT INTO audit_log (action, resource, resource_id, details) SELECT 'x', 'user', 'u1', repeat('m', 200) || '@x' FROM generate_series(1, 900)`,
		`INSERT INTO credit_grant_claims (claim_kind, claim_value, user_id, org_id) SELECT 'email', repeat('m', 200) || i || '@x', 'u1', 'o1' FROM generate_series(1, 900) i`,
	)
	ctx := context.Background()
	t.Run("audit rows", func(t *testing.T) {
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		dropAfter(proxy, 20000)
		if found, err := store.hashAuditRows(ctx, tx, "u1"); err == nil {
			t.Fatalf("a read that broke off finished the step, %d addresses", len(found))
		}
	})
	t.Run("a column of addresses", func(t *testing.T) {
		tx, err := store.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		dropAfter(proxy, 20000)
		applied := 0
		plain, err := store.hashColumn(ctx, tx, "u1", accountClaimsSQL, func(_, _ string) error { applied++; return nil })
		if err == nil {
			t.Fatalf("a read that broke off finished the step, %d of 900 hashed", len(plain))
		}
		if applied != 0 {
			t.Errorf("%d rows written from a read that broke off", applied)
		}
	})
}
