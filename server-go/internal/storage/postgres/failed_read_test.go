package postgres

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// EXC-1422: with the database away, an org or a member is not "not found".
func TestAnOrgOrMemberThatCannotBeReadIsNotSaidToBeGone(t *testing.T) {
	db, err := sql.Open("postgres", "postgres://u:p@127.0.0.1:1/none?sslmode=disable&connect_timeout=2")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := &Store{db: db}
	ctx := context.Background()
	reads := map[string]func() error{
		"org by id":      func() error { _, err := store.FindOrgByID(ctx, "o"); return err },
		"org by slug":    func() error { _, err := store.FindOrgBySlug(ctx, "o"); return err },
		"org member":     func() error { _, err := store.GetOrgMember(ctx, "o", "u"); return err },
		"project member": func() error { _, err := store.GetProjectMember(ctx, "p", "u"); return err },
	}
	for name, read := range reads {
		t.Run(name, func(t *testing.T) {
			if err := read(); err == nil || strings.Contains(err.Error(), "not found") {
				t.Fatalf("answered %v; want the failed read", err)
			}
		})
	}
}
