package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type matrixQueue struct{}

func (matrixQueue) RouteQueue(context.Context) (storage.Queue, error) {
	return storage.Queue{Open: 7}, nil
}
func (matrixQueue) HoldRoute(context.Context, string) (bool, bool, error)     { return true, false, nil }
func (matrixQueue) StartRoute(context.Context, string) (bool, error)          { return true, nil }
func (matrixQueue) Accept(context.Context, storage.QueueBefore) (bool, error) { return true, nil }

type matrixQueueAudit struct{}

func (matrixQueueAudit) LogAudit(context.Context, *domain.AuditEntry) error { return nil }

// The staff page through the real router, as a platform admin's session.
func TestStaffReachTheQueuesPage(t *testing.T) {
	router, _, admins := buildMatrixWith(t, config.AppConfig{DeploymentMode: "selfhosted"}, func(d *handlerDeps) {
		analyticsOn(d)
		d.adminQueueHandler = handler.NewAdminQueueHandler(matrixQueue{}, matrixQueueAudit{}, nil)
	})
	code, body := matrixBody(router, "/api/admin/queue", admins[callerAdminSession])
	if code != http.StatusOK {
		t.Errorf("GET /api/admin/queue as staff = %d %s", code, body)
	}
	for _, path := range []string{"/api/admin/queue/accept", "/api/admin/queue/p/hold", "/api/admin/queue/p/start"} {
		t.Logf("POST %s = %+v", path, matrixAnswer(router, http.MethodPost, path, admins[callerAdminSession]))
		if row, ok := routepolicy.Lookup(http.MethodPost, path); !ok || row.Action != authz.PlatformManageQueue {
			t.Errorf("POST %s: row %v %+v, want one that asks for %s", path, ok, row, authz.PlatformManageQueue)
		}
	}
}

// The same with the policy gate, which every real server has.
func TestStaffReachTheQueuesPageOnARealServer(t *testing.T) {
	source := newEnforceSource()
	harness, principals := policyRouterTweaked(t, func(*domain.DatabaseInstance) {}, func(d *handlerDeps) {
		d.adminQueueHandler = handler.NewAdminQueueHandler(matrixQueue{}, matrixQueueAudit{}, nil)
		d.iamEnforce = enforce.New(enforce.Options{Directory: source, Grants: source})
	})
	source.matrixIAM.platform = harness.platform
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/api/admin/network/attacks", ""}, {"GET", "/api/admin/queue", ""},
		{"POST", "/api/admin/queue/accept", `{"reason":"x","seen":{"jobs":1,"highest":1,"onHold":0}}`},
		{"POST", "/api/admin/queue/p/hold", `{"reason":"x"}`}, {"POST", "/api/admin/queue/p/start", `{"reason":"x"}`},
	} {
		best := map[string]int{}
		for _, p := range principals {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			if p.token != "" {
				req.Header.Set("Authorization", "Bearer "+p.token)
			}
			rec := httptest.NewRecorder()
			harness.router.ServeHTTP(rec, req)
			best[p.Name] = rec.Code
		}
		t.Logf("%s %s: %v", c.method, c.path, best)
		if best["platformAdmin"] != http.StatusOK {
			t.Errorf("%s %s: staff read %d", c.method, c.path, best["platformAdmin"])
		}
	}
}
