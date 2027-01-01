package main

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

var (
	_ storage.DatabaseEndpointStore  = (*pgstore.Store)(nil)
	_ storage.DBSourceAllowListStore = (*pgstore.Store)(nil)
)

type portStore struct {
	storage.PlatformStore
	storage.DatabaseEndpointStore
	storage.DBSourceAllowListStore
	public bool
	access domain.DBSourceAccess
	err    error
}

func (p portStore) GetDatabaseEndpoint(context.Context, string) (domain.DBEndpoint, error) {
	return domain.DBEndpoint{PublicEnabled: p.public, Port: 31000}, p.err
}

func (p portStore) GetDBSourceAllowList(context.Context, string) (domain.DBSourceAllowList, error) {
	return domain.DBSourceAllowList{Access: p.access}, p.err
}

func TestWhoCanReachAFullDatabaseIsReadFromThePortAndItsList(t *testing.T) {
	k8sProject := &domain.DatabaseInstance{ProjectID: "p1", DeploymentMode: domain.ModeK8s}
	docker := &domain.DatabaseInstance{ProjectID: "p1", DeploymentMode: domain.ModeDocker}
	for name, tc := range map[string]struct {
		store portStore
		cfg   config.AppConfig
		inst  *domain.DatabaseInstance
		want  bool
		fails bool
	}{
		"any address":                  {store: portStore{public: true, access: domain.DBSourceAccessAny}, inst: k8sProject, want: true},
		"opened before lists existed":  {store: portStore{public: true}, inst: k8sProject, want: true},
		"listed":                       {store: portStore{public: true, access: domain.DBSourceAccessListed}, inst: k8sProject},
		"closed":                       {store: portStore{access: domain.DBSourceAccessAny}, inst: k8sProject},
		"platform database down":       {store: portStore{err: errors.New("down")}, inst: k8sProject, fails: true},
		"single host, loopback":        {inst: docker},
		"single host, every interface": {cfg: config.AppConfig{DockerDBPublic: true}, inst: docker, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := openToAnyAddress(tc.cfg, tc.store)(context.Background(), tc.inst)
			if got != tc.want || (err != nil) != tc.fails {
				t.Fatalf("open = %v, %v", got, err)
			}
		})
	}
}
