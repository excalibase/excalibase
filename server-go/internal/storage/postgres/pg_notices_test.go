package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/excalibase/provisioning-poc/internal/banner"
)

func mockedNotices(t *testing.T) (*Notices, sqlmock.Sqlmock) {
	t.Helper()
	store, mock := mockedStore(t)
	return NewNotices(store.db), mock
}

var noticeNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func sampleNotice(link string) banner.Notice {
	return banner.Notice{ID: "n1", Text: "t", Level: banner.LevelInfo, Link: link, StartsAt: noticeNow, EndsAt: noticeNow.Add(time.Hour), CreatedBy: "admin", CreatedAt: noticeNow}
}

func TestPublishEndsTheOpenNoticesThenInsertsInOneTransaction(t *testing.T) {
	store, mock := mockedNotices(t)
	mock.ExpectBegin()
	mock.ExpectExec(`pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`UPDATE studio_notices SET ends_at`).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`INSERT INTO studio_notices`).WithArgs("n1", "t", "info", nil, noticeNow, noticeNow.Add(time.Hour), "admin", noticeNow).WillReturnResult(sqlmock.NewResult(1, 1))
	mock.ExpectCommit()
	if _, err := store.Publish(context.Background(), sampleNotice(""), noticeNow); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPublishStoresALinkAndRollsBackOnFailure(t *testing.T) {
	store, mock := mockedNotices(t)
	mock.ExpectBegin()
	mock.ExpectExec(`pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`UPDATE studio_notices`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`INSERT INTO studio_notices`).WithArgs("n1", "t", "info", "https://s.test", noticeNow, noticeNow.Add(time.Hour), "admin", noticeNow).WillReturnError(errDatabaseDown)
	mock.ExpectRollback()
	if _, err := store.Publish(context.Background(), sampleNotice("https://s.test"), noticeNow); err == nil {
		t.Fatal("an insert failure must surface")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestPublishSurfacesEachStepFailure(t *testing.T) {
	steps := []func(sqlmock.Sqlmock){
		func(m sqlmock.Sqlmock) { m.ExpectBegin().WillReturnError(errDatabaseDown) },
		func(m sqlmock.Sqlmock) {
			m.ExpectBegin()
			m.ExpectExec(`pg_advisory_xact_lock`).WillReturnError(errDatabaseDown)
		},
		func(m sqlmock.Sqlmock) {
			m.ExpectBegin()
			m.ExpectExec(`pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
			m.ExpectExec(`UPDATE studio_notices`).WillReturnError(errDatabaseDown)
		},
		func(m sqlmock.Sqlmock) {
			m.ExpectBegin()
			m.ExpectExec(`pg_advisory_xact_lock`).WillReturnResult(sqlmock.NewResult(0, 0))
			m.ExpectExec(`UPDATE studio_notices`).WillReturnResult(sqlmock.NewResult(0, 0))
			m.ExpectExec(`INSERT INTO studio_notices`).WillReturnResult(sqlmock.NewResult(1, 1))
			m.ExpectCommit().WillReturnError(errDatabaseDown)
		},
	}
	for i, arrange := range steps {
		store, mock := mockedNotices(t)
		arrange(mock)
		if _, err := store.Publish(context.Background(), sampleNotice(""), noticeNow); err == nil {
			t.Errorf("step %d: want an error", i)
		}
	}
}

func TestEndReportsWhetherAnOpenNoticeWasFound(t *testing.T) {
	store, mock := mockedNotices(t)
	mock.ExpectExec(`UPDATE studio_notices SET ends_at`).WithArgs("n1", noticeNow).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(`UPDATE studio_notices SET ends_at`).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(`UPDATE studio_notices SET ends_at`).WillReturnError(errDatabaseDown)
	if found, err := store.End(context.Background(), "n1", noticeNow); err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if found, err := store.End(context.Background(), "n1", noticeNow); err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if _, err := store.End(context.Background(), "n1", noticeNow); err == nil {
		t.Fatal("a database failure must surface")
	}
}

var noticeCols = []string{"id", "text", "level", "link", "starts_at", "ends_at", "created_by", "created_at"}

func TestActiveReadsTheOpenNoticeOrNone(t *testing.T) {
	store, mock := mockedNotices(t)
	mock.ExpectQuery(`FROM studio_notices WHERE starts_at`).WillReturnRows(sqlmock.NewRows(noticeCols).AddRow("n1", "t", "info", "", noticeNow, noticeNow.Add(time.Hour), "admin", noticeNow))
	mock.ExpectQuery(`FROM studio_notices WHERE starts_at`).WillReturnRows(sqlmock.NewRows(noticeCols))
	mock.ExpectQuery(`FROM studio_notices WHERE starts_at`).WillReturnError(errDatabaseDown)
	if got, err := store.Active(context.Background(), noticeNow); err != nil || got == nil || got.ID != "n1" {
		t.Fatalf("got %+v %v", got, err)
	}
	if got, err := store.Active(context.Background(), noticeNow); err != nil || got != nil {
		t.Fatalf("no row must read as no notice: %+v %v", got, err)
	}
	if _, err := store.Active(context.Background(), noticeNow); err == nil {
		t.Fatal("a database failure must not read as no notice")
	}
}

func TestRecentListsAndSurfacesFailures(t *testing.T) {
	store, mock := mockedNotices(t)
	mock.ExpectQuery(`FROM studio_notices ORDER BY created_at`).WillReturnRows(sqlmock.NewRows(noticeCols).AddRow("n1", "t", "info", "", noticeNow, noticeNow, "admin", noticeNow))
	mock.ExpectQuery(`FROM studio_notices ORDER BY created_at`).WillReturnRows(sqlmock.NewRows(noticeCols).AddRow("n1", "t", "info", "", "not a time", noticeNow, "admin", noticeNow))
	mock.ExpectQuery(`FROM studio_notices ORDER BY created_at`).WillReturnError(errDatabaseDown)
	if list, err := store.Recent(context.Background(), 5); err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	if _, err := store.Recent(context.Background(), 5); err == nil {
		t.Fatal("a bad row must surface")
	}
	if _, err := store.Recent(context.Background(), 5); err == nil {
		t.Fatal("a query failure must surface")
	}
}
