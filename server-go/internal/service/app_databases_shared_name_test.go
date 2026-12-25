package service

import (
	"context"
	"errors"
	"testing"
)

// EXC-1185: a project that already holds several databases all named alike.
func sharedNameFixture(t *testing.T) *appDatabasesFixture {
	t.Helper()
	f := newAppDatabasesFixture(t)
	f.instances.Items[appDBSecond].DatabaseName = resolverDatabase
	return f
}

func TestAReferenceKeepsMeaningTheFirstDatabaseWhenANewerOneSharesItsName(t *testing.T) {
	f := sharedNameFixture(t)
	if got := f.foundID(t, true, appDBFirst, resolverDatabase); got != appDBFirst {
		t.Fatalf("found %q, want the first database %q", got, appDBFirst)
	}
}

func TestADatabaseIsReferencedByItsId(t *testing.T) {
	f := sharedNameFixture(t)
	for _, id := range []string{appDBFirst, appDBSecond} {
		if got := f.foundID(t, true, appDBFirst, id); got != id {
			t.Fatalf("found %q by id, want %q", got, id)
		}
	}
	if got := f.foundID(t, true, appDBFirst, appDBOther); got != "" {
		t.Fatalf("another project's database was found by id: %q", got)
	}
}

func TestASharedNameIsNotGuessedForAppsOfANewerDatabase(t *testing.T) {
	f := sharedNameFixture(t)
	_, err := f.finder(true).Find(context.Background(), appDBSecond, resolverDatabase)
	if !errors.Is(err, ErrDatabaseNameAmbiguous) {
		t.Fatalf("err = %v, want the name refused as ambiguous", err)
	}
}

func TestASharedNameTheFirstDatabaseDoesNotHaveIsNotGuessed(t *testing.T) {
	f := newAppDatabasesFixture(t)
	f.addDatabase(t, f.containerA, "proj-third1", appDBOrders, "ns-third")
	_, err := f.finder(true).Find(context.Background(), appDBFirst, appDBOrders)
	if !errors.Is(err, ErrDatabaseNameAmbiguous) {
		t.Fatalf("err = %v, want the name refused as ambiguous", err)
	}
}
