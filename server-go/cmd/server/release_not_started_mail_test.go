package main

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// ownedStore has one project. Its owner row is someone who left; its owner by policy is someone else.
type ownedStore struct {
	storage.PlatformStore
	db *sql.DB
}

func (s ownedStore) DB() *sql.DB { return s.db }
func (ownedStore) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	return &domain.DatabaseInstance{ProjectID: id, ProjectName: "Shop", OrgID: "org-1"}, nil
}
func (ownedStore) ListOrgMembers(context.Context, string) ([]*domain.OrgMember, error) {
	return []*domain.OrgMember{{Role: "owner", Email: "left@example.test"}}, nil
}
func (ownedStore) PolicyOwnerAddresses(context.Context, string) ([]string, error) {
	return []string{"owner@example.test"}, nil
}

type keptMail struct{ sent []email.Message }

func (k *keptMail) Send(_ context.Context, msg email.Message) (string, error) {
	k.sent = append(k.sent, msg)
	return "id", nil
}

// The server's own notice reaches the owners by policy, with a link to the app; with no mail server it notes nothing.
func TestTheServersNoticeOfAnAppGivenUpReachesItsOwners(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	cfg := config.AppConfig{EmailFromAddress: "a@example.test", StudioURL: "https://s.example.test"}

	mock.ExpectQuery("SELECT doc FROM apps").WillReturnRows(sqlmock.NewRows([]string{"doc"}).AddRow([]byte(`{"id":"app_1","projectId":"proj_1","name":"web"}`)))
	mock.ExpectExec("UPDATE apps SET doc").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("UPDATE apps SET doc").WillReturnResult(sqlmock.NewResult(0, 1))
	notStartedNotice(cfg, ownedStore{db: db}, email.NewNoopSender())(t.Context(), "proj_1", "app_1", false)
	mail := &keptMail{}
	notStartedNotice(cfg, ownedStore{db: db}, mail)(t.Context(), "proj_1", "app_1", false)

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
	if len(mail.sent) != 1 || !slices.Equal(mail.sent[0].To, []string{"owner@example.test"}) || !strings.Contains(mail.sent[0].TextBody, "https://s.example.test/project/proj_1/containers/app_1") {
		t.Fatalf("sent %+v", mail.sent)
	}
}
