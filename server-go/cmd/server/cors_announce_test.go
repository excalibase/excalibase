package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apppreviews"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1128: a deploy that changes a project's CORS list tells auth, as the CORS endpoints do.

type corsStoreStub struct {
	storage.PlatformStore
	apppreviews.Origins
	added    bool
	released []string
	err      error
}

func (s corsStoreStub) AddCorsOrigin(context.Context, string, string, string) (bool, []string, error) {
	return s.added, nil, s.err
}

func (s corsStoreStub) ReleaseAppCorsOrigins(context.Context, string, string) ([]string, error) {
	return s.released, s.err
}

type policyEvents struct {
	service.ProjectEventPublisher
	projects []string
}

func (p *policyEvents) PublishPolicyChange(_ context.Context, event domain.PolicyChangeEvent) {
	p.projects = append(p.projects, event.ProjectID)
}

func (p *policyEvents) PublishConfirmed(ctx context.Context, evt domain.PolicyChangeEvent) error {
	p.PublishPolicyChange(ctx, evt)
	return nil
}

func TestProjectCorsListAnnouncesOnlyARealChange(t *testing.T) {
	const origin = "https://preview.example.test"
	failed := errors.New("not written")
	for name, tc := range map[string]struct {
		store   corsStoreStub
		release bool
		want    int
	}{
		"an added origin":           {store: corsStoreStub{added: true}, want: 1},
		"an origin already listed":  {store: corsStoreStub{}},
		"an add that failed":        {store: corsStoreStub{added: true, err: failed}},
		"a released origin":         {store: corsStoreStub{released: []string{origin}}, release: true, want: 1},
		"a release that freed none": {store: corsStoreStub{}, release: true},
		"a release that failed":     {store: corsStoreStub{released: []string{origin}, err: failed}, release: true},
	} {
		t.Run(name, func(t *testing.T) {
			events := &policyEvents{}
			svc := &service.ProvisioningService{}
			svc.SetProjectEventPublisher(events)
			list := projectCorsList(tc.store, svc)

			var err error
			if tc.release {
				_, err = list.ReleaseAppCorsOrigins(context.Background(), "proj-a", "owner")
			} else {
				_, _, err = list.AddCorsOrigin(context.Background(), "proj-a", origin, "owner")
			}

			if !errors.Is(err, tc.store.err) {
				t.Fatalf("err = %v, want the store's %v", err, tc.store.err)
			}
			if len(events.projects) != tc.want {
				t.Fatalf("announced %v, want %d for proj-a", events.projects, tc.want)
			}
			if tc.want == 1 && events.projects[0] != "proj-a" {
				t.Fatalf("announced %v, want proj-a", events.projects)
			}
		})
	}
}
