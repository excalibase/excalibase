package handler

import (
	"errors"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func (f *fakeAppStore) Stop(string, string, []string, apphost.StoppedBy) (*apphost.App, error) {
	return nil, errors.New("not used")
}

func (f *fakeAppStore) Resumed(string, string, string) (*apphost.App, error) {
	return nil, errors.New("not used")
}
